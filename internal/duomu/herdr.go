package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"
)

var herdrReaderPool = sync.Pool{
	New: func() any { return bufio.NewReaderSize(nil, 256*1024) },
}

// herdrConn is a minimal client for one herdr socket API: newline-delimited
// JSON requests of the form {"id","method","params"} answered by
// {"id","result"} or {"id","error":{"code","message"}}. dial reaches the socket
// either directly (this machine) or through a node tunnel (another machine).
type herdrConn struct {
	dial func(ctx context.Context) (net.Conn, error)
	seq  atomic.Uint64
}

func unixDialer(socket string) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		c, err := dialHerdr(ctx, socket)
		if err != nil {
			return nil, fmt.Errorf("herdr socket unavailable (is `herdr server` running?): %w", err)
		}
		return c, nil
	}
}

var startHerdrServerFn = startHerdrServer

// dialHerdr connects to this computer's herdr. When the default socket has
// nothing listening (e.g. after a restart or logout), start herdr's server in
// the background and try again. Non-default sockets and DUOMU_NO_AUTO_HERDR=1
// return the original dial error without starting herdr.
func dialHerdr(ctx context.Context, socket string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	// Only a socket that isn't there (or that nobody listens on) means herdr
	// isn't running; a dial that ran out of time is just late.
	if err == nil || !herdrNotListening(err) || !canAutoStartHerdr(socket) {
		return c, err
	}
	if !startHerdrServerFn() {
		return nil, withHerdrHostTrouble(err)
	}
	for i := 0; i < 40; i++ {
		select {
		case <-ctx.Done():
			return nil, withHerdrHostTrouble(err)
		case <-time.After(250 * time.Millisecond):
		}
		if c, err2 := d.DialContext(ctx, "unix", socket); err2 == nil {
			return c, nil
		}
	}
	return nil, withHerdrHostTrouble(err)
}

var herdrStarted atomic.Int64 // unix seconds of the last start we made

const herdrScopeStartupWindow = 2 * time.Second

// startHerdrServer runs `herdr server` detached, at most once in 30s.
func startHerdrServer() bool {
	now := time.Now().Unix()
	last := herdrStarted.Load()
	if now-last < 30 || !herdrStarted.CompareAndSwap(last, now) {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Printf("start herdr server: %v", err)
		return false
	}
	bin := findBin("herdr", home)
	if bin == "" {
		return false
	}
	return launchHerdrServer(bin, home)
}

func launchHerdrServer(bin, home string) bool {
	if herdrHostInstalled(home) {
		log.Print("herdr is not running: herdr-host will start it")
		time.AfterFunc(herdrHostGrace, func() {
			reviveHerdrHost(home, func() error { return dialHerdrOnce(defaultHerdrSocket(home)) })
		})
		return true
	}
	herdrHostTrouble.Store("")
	if runtime.GOOS == "linux" {
		// setsid alone leaves herdr in the service's cgroup.
		cmd := exec.Command("systemd-run", "--user", "--scope", "--collect", "--quiet", "--description=herdr server", "--", bin, "server")
		err := startDetachedHerdrCommand(cmd, home)
		if err == nil {
			retryUntil := time.Now().Add(herdrScopeStartupWindow)
			log.Printf("starting herdr server via systemd-run (pid %d)", cmd.Process.Pid)
			go func() {
				if herdrScopeFailedEarly(cmd, retryUntil) {
					log.Print("retrying herdr server directly")
					startHerdrDirectly(bin, home)
				}
			}()
			return true
		}
		log.Printf("start herdr server in systemd scope: %v; retrying herdr server directly", err)
	}
	return startHerdrDirectly(bin, home)
}

func herdrScopeFailedEarly(cmd *exec.Cmd, retryUntil time.Time) bool {
	if err := cmd.Wait(); err != nil {
		log.Printf("herdr server in systemd scope exited: %v", err)
		// An early failure can be a missing or unreachable user bus.
		return time.Now().Before(retryUntil)
	}
	return false
}

func startHerdrDirectly(bin, home string) bool {
	cmd := exec.Command(bin, "server")
	if err := startDetachedHerdrCommand(cmd, home); err != nil {
		log.Printf("start herdr server: %v", err)
		return false
	}
	log.Printf("herdr was not running: started `herdr server` (pid %d)", cmd.Process.Pid)
	go func() {
		if err := cmd.Wait(); err != nil {
			log.Printf("herdr server exited: %v", err)
		}
	}()
	return true
}

func startDetachedHerdrCommand(cmd *exec.Cmd, home string) error {
	cmd.Dir = home
	if env, changed := applyLinuxHeadlessKeyringEnv(runtime.GOOS, home, cmd.Env); changed {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // outlives us, like the one a terminal starts
	return cmd.Start()
}

type HerdrError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *HerdrError) Error() string { return e.Code + ": " + e.Message }

func isReadOnlyHerdrMethod(method string) bool {
	switch method {
	case "workspace.list", "pane.list", "agent.list", "pane.read", "workspace.get", "pane.get":
		return true
	}
	return false
}

type promptAttemptTrackerKey struct{}

type promptAttemptTracker struct {
	wrote atomic.Bool
}

func withPromptAttemptTracker(ctx context.Context, tr *promptAttemptTracker) context.Context {
	return context.WithValue(ctx, promptAttemptTrackerKey{}, tr)
}

func promptTrackerFrom(ctx context.Context) *promptAttemptTracker {
	tr, _ := ctx.Value(promptAttemptTrackerKey{}).(*promptAttemptTracker)
	return tr
}

func isPromptWriteMethod(method string) bool {
	return method == "agent.prompt" || method == herdrPaneSendText || method == herdrPaneSendKeys
}

func isYamuxConn(c net.Conn) bool {
	for c != nil {
		if _, ok := c.(*yamux.Stream); ok {
			return true
		}
		u, ok := c.(interface{ Unwrap() net.Conn })
		if !ok {
			return false
		}
		c = u.Unwrap()
	}
	return false
}

// promptWriteConfirmedNotQueued reports whether a failed write RPC is known to
// have placed zero bytes into any transport send queue or kernel buffer.
func promptWriteConfirmedNotQueued(c net.Conn, n int, err error) bool {
	if err == nil || n > 0 {
		return false
	}
	if errors.Is(err, yamux.ErrStreamClosed) || errors.Is(err, yamux.ErrConnectionReset) || errors.Is(err, yamux.ErrTimeout) {
		return true
	}
	if isYamuxConn(c) || errors.Is(err, yamux.ErrConnectionWriteTimeout) || errors.Is(err, yamux.ErrSessionShutdown) {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ENOTCONN) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EBADF)
}

func normalizeHerdrCallErr(ctx context.Context, method string, err error) error {
	if ce := ctx.Err(); ce != nil {
		return fmt.Errorf("herdr %s: %w", method, ce)
	}
	if dl, ok := ctx.Deadline(); ok && isTimeoutErr(err) && !time.Now().Before(dl) {
		return fmt.Errorf("herdr %s: %w", method, context.DeadlineExceeded)
	}
	return fmt.Errorf("herdr %s: %w", method, err)
}

// call sends one request on a fresh connection and returns the raw result.
func (h *herdrConn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	cancelable := isReadOnlyHerdrMethod(method)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("herdr %s: %w", method, err)
	}
	if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) {
		return nil, fmt.Errorf("herdr %s: %w", method, context.DeadlineExceeded)
	}
	if params == nil {
		params = map[string]any{}
	}
	conn, err := h.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	} else {
		conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	if cancelable {
		stopCancel := context.AfterFunc(ctx, func() {
			_ = conn.SetDeadline(time.Now())
			_ = conn.Close()
		})
		defer stopCancel()
	}

	id := "co-" + strconv.FormatUint(h.seq.Add(1), 10)
	req, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	n, err := conn.Write(append(req, '\n'))
	if isPromptWriteMethod(method) && !promptWriteConfirmedNotQueued(conn, n, err) {
		if tr := promptTrackerFrom(ctx); tr != nil {
			tr.wrote.Store(true)
		}
	}
	if err != nil {
		return nil, normalizeHerdrCallErr(ctx, method, err)
	}

	r := herdrReaderPool.Get().(*bufio.Reader)
	r.Reset(conn)
	defer func() {
		r.Reset(nil)
		herdrReaderPool.Put(r)
	}()
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return nil, normalizeHerdrCallErr(ctx, method, err)
		}
		var env struct {
			ID     string          `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *HerdrError     `json:"error"`
		}
		if json.Unmarshal(line, &env) != nil || env.ID != id {
			continue
		}
		if env.Error != nil {
			return nil, env.Error
		}
		return env.Result, nil
	}
}

// ---- typed views over the parts of the API Duomu uses ----

type Workspace struct {
	ID          string `json:"workspace_id"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
	AgentStatus string `json:"agent_status"`
	PaneCount   int    `json:"pane_count"`
	Focused     bool   `json:"focused"`
}

type Pane struct {
	ID            string      `json:"pane_id"`
	WorkspaceID   string      `json:"workspace_id"`
	TabID         string      `json:"tab_id"`
	Agent         *string     `json:"agent"`
	DisplayAgent  *string     `json:"display_agent"`
	AgentStatus   string      `json:"agent_status"`
	Cwd           *string     `json:"cwd"`
	ForegroundCwd *string     `json:"foreground_cwd"`
	Title         *string     `json:"terminal_title_stripped"`
	Revision      uint64      `json:"revision"`
	Focused       bool        `json:"focused"`
	Scroll        *PaneScroll `json:"scroll"`
}

// PaneScroll is herdr's scrollback for a pane: none (0) while a program
// draws on the alternate screen.
type PaneScroll struct {
	MaxOffset uint64 `json:"max_offset_from_bottom"`
}

type Agent struct {
	Name          *string       `json:"name"`
	PaneID        string        `json:"pane_id"`
	WorkspaceID   string        `json:"workspace_id"`
	Agent         *string       `json:"agent"`
	DisplayAgent  *string       `json:"display_agent"`
	AgentStatus   string        `json:"agent_status"`
	Cwd           *string       `json:"cwd"`
	Ready         bool          `json:"interactive_ready"`
	LaunchPending bool          `json:"launch_pending"`
	StateSeq      uint64        `json:"state_change_seq"`
	CompletionSeq uint64        `json:"completion_seq"`
	TerminalTitle string        `json:"terminal_title_stripped"`
	Session       *agentSession `json:"agent_session"`
}

type ReadResult struct {
	Text      string `json:"text"`
	Revision  uint64 `json:"revision"`
	Truncated bool   `json:"truncated"`
}

type Rect struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

type PaneProcessInfo struct {
	PaneID              string        `json:"pane_id"`
	ShellPID            int           `json:"shell_pid"`
	TTY                 string        `json:"tty"`
	ForegroundGroup     *int          `json:"foreground_process_group_id"`
	ForegroundProcesses []PaneProcess `json:"foreground_processes"`
}

type PaneProcess struct {
	PID  int      `json:"pid"`
	Name string   `json:"name"`
	Argv []string `json:"argv"`
}

func (h *Herdr) Workspaces(ctx context.Context) ([]Workspace, error) {
	var r struct {
		Workspaces []Workspace `json:"workspaces"`
	}
	err := h.Call(ctx, "workspace.list", nil, &r)
	return r.Workspaces, err
}

func (h *Herdr) Panes(ctx context.Context) ([]Pane, error) {
	var r struct {
		Panes []Pane `json:"panes"`
	}
	err := h.Call(ctx, "pane.list", nil, &r)
	return r.Panes, err
}

func (h *Herdr) Agents(ctx context.Context) ([]Agent, error) {
	var r struct {
		Agents []Agent `json:"agents"`
	}
	err := h.Call(ctx, "agent.list", nil, &r)
	return r.Agents, err
}

func (h *Herdr) Pane(ctx context.Context, id string) (Pane, error) {
	var r struct {
		Pane Pane `json:"pane"`
	}
	err := h.Call(ctx, "pane.get", map[string]any{"pane_id": id}, &r)
	return r.Pane, err
}

const (
	herdrPaneSendText = "pane.send_text"
	herdrPaneSendKeys = "pane.send_keys"
)

func (h *Herdr) SendText(ctx context.Context, paneID, text string) error {
	return h.writePane(ctx, paneID, func() error {
		return h.Call(ctx, herdrPaneSendText, map[string]any{"pane_id": paneID, "text": text}, nil)
	})
}

func (h *Herdr) SendKeys(ctx context.Context, paneID string, keys ...string) error {
	return h.writePane(ctx, paneID, func() error {
		return h.Call(ctx, herdrPaneSendKeys, map[string]any{"pane_id": paneID, "keys": keys}, nil)
	})
}

// ClosePane closes a pane under its write lock, so it can't land between a
// checked write's check and its write.
func (h *Herdr) ClosePane(ctx context.Context, paneID string) error {
	return h.writePane(ctx, paneID, func() error {
		return h.Call(ctx, "pane.close", map[string]any{"pane_id": paneID}, nil)
	})
}

// Type types a line at a pane's prompt and presses enter.
func (h *Herdr) Type(ctx context.Context, pane, text string) error {
	if err := h.SendText(ctx, pane, text); err != nil {
		return err
	}
	return h.SendKeys(ctx, pane, "enter")
}

type inflightRead struct {
	done chan struct{}
	res  ReadResult
	err  error
}

func (h *Herdr) Read(ctx context.Context, paneID, source, format string, lines int) (ReadResult, error) {
	if source == "detection" && format == "text" && lines == 0 && paneID != "" {
		return h.readDetection(ctx, paneID)
	}
	return h.readRaw(ctx, paneID, source, format, lines)
}

// ReadFresh issues an independent pane.read directly without coalescing into
// any earlier in-flight detection read, so safety-critical checks always see
// live terminal state.
func (h *Herdr) ReadFresh(ctx context.Context, paneID, source, format string, lines int) (ReadResult, error) {
	return h.readRaw(ctx, paneID, source, format, lines)
}

func (h *Herdr) readDetection(ctx context.Context, paneID string) (ReadResult, error) {
	for {
		h.mu.Lock()
		ensureMap(&h.reading)
		if f := h.reading[paneID]; f != nil {
			h.mu.Unlock()
			select {
			case <-f.done:
				if errors.Is(f.err, context.Canceled) && ctx.Err() == nil {
					continue
				}
				return f.res, f.err
			case <-ctx.Done():
				return ReadResult{}, ctx.Err()
			}
		}
		f := &inflightRead{done: make(chan struct{})}
		h.reading[paneID] = f
		h.mu.Unlock()

		res, err := h.readRaw(ctx, paneID, "detection", "text", 0)
		f.res, f.err = res, err
		h.mu.Lock()
		if h.reading[paneID] == f {
			delete(h.reading, paneID)
		}
		h.mu.Unlock()
		close(f.done)
		return res, err
	}
}

func (h *Herdr) readRaw(ctx context.Context, paneID, source, format string, lines int) (ReadResult, error) {
	p := map[string]any{"pane_id": paneID, "source": source, "format": format, "strip_ansi": format != "ansi"}
	if lines > 0 {
		p["lines"] = lines
	}
	var r struct {
		Read ReadResult `json:"read"`
	}
	err := h.Call(ctx, "pane.read", p, &r)
	return r.Read, err
}

// ReadFast runs an idempotent local pane.read with optional hedging: if herdr
// hasn't answered within hedgeAfter (e.g. its occasional 100ms accept-loop
// stall on a fresh socket), a second read is fired on a fresh connection and
// the first response wins. Remote panes and zero hedgeAfter call Read directly.
func (h *Herdr) ReadFast(ctx context.Context, paneID, source, format string, lines int, hedgeAfter time.Duration) (ReadResult, error) {
	if hedgeAfter <= 0 || machineOf(paneID) != "" {
		return h.Read(ctx, paneID, source, format, lines)
	}
	type resErr struct {
		res ReadResult
		err error
	}
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan resErr, 2)
	fire := func() {
		r, e := h.Read(hctx, paneID, source, format, lines)
		ch <- resErr{r, e}
	}
	go fire()
	timer := time.NewTimer(hedgeAfter)
	defer timer.Stop()
	select {
	case out := <-ch:
		return out.res, out.err
	case <-timer.C:
		go fire()
		out := <-ch
		return out.res, out.err
	}
}

func (h *Herdr) PaneSize(ctx context.Context, paneID string) (Rect, error) {
	var r struct {
		Layout struct {
			Panes []struct {
				ID   string `json:"pane_id"`
				Rect Rect   `json:"rect"`
			} `json:"panes"`
		} `json:"layout"`
	}
	if err := h.Call(ctx, "pane.layout", map[string]any{"pane_id": paneID}, &r); err != nil {
		return Rect{}, err
	}
	for _, p := range r.Layout.Panes {
		if p.ID == paneID {
			return p.Rect, nil
		}
	}
	return Rect{Width: 120, Height: 40}, nil
}

func (h *Herdr) PaneProcessInfo(ctx context.Context, paneID string) (PaneProcessInfo, error) {
	var r struct {
		ProcessInfo PaneProcessInfo `json:"process_info"`
	}
	err := h.Call(ctx, "pane.process_info", map[string]any{"pane_id": paneID}, &r)
	return r.ProcessInfo, err
}

// CreateWorkspace opens a new workspace (one shell pane) without stealing the
// TUI user's focus and returns its root pane id.
func (h *Herdr) CreateWorkspace(ctx context.Context, machine, cwd, label string) (workspaceID, paneID string, err error) {
	return h.createWorkspace(ctx, machine, cwd, label, nil)
}

func (h *Herdr) createWorkspace(ctx context.Context, machine, cwd, label string, env map[string]string) (workspaceID, paneID string, err error) {
	var r struct {
		Workspace struct {
			ID string `json:"workspace_id"`
		} `json:"workspace"`
		RootPane struct {
			ID string `json:"pane_id"`
		} `json:"root_pane"`
	}
	p := map[string]any{"label": label, "focus": false, "_machine": machine}
	if len(env) > 0 {
		p["env"] = env
	}
	if cwd != "" {
		p["cwd"] = cwd
	}
	err = h.Call(ctx, "workspace.create", p, &r)
	return r.Workspace.ID, r.RootPane.ID, err
}
