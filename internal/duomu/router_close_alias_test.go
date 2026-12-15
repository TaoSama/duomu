package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type shiftedMockWorkspace struct {
	id    string
	panes []string
}

type shiftedHerdrMock struct {
	mu             sync.Mutex
	home           string
	workspaces     []*shiftedMockWorkspace
	routerPane     string
	supportGet     bool
	eofNextWSGet   atomic.Bool
	eofNextPaneGet atomic.Bool
	beforeClose    func()
	closedCalls    []string
	delay          atomic.Int64
	holdFirst      chan struct{}
	firstIn        chan struct{}
	firstHeld      atomic.Bool
}

func newShiftedHerdrMock(home string) *shiftedHerdrMock {
	return &shiftedHerdrMock{
		home:       home,
		supportGet: true,
		workspaces: []*shiftedMockWorkspace{
			{id: "w2", panes: []string{"w2:p1"}},
			{id: "w3", panes: []string{"w3:p1"}},
		},
		routerPane: "w2:p1",
	}
}

func (m *shiftedHerdrMock) resolveWSLocked(id string) (*shiftedMockWorkspace, int) {
	for i, w := range m.workspaces {
		if w.id == id {
			return w, i
		}
	}
	if n, ok := parseHerdrPositiveUint(strings.TrimPrefix(id, "w_")); ok && n <= len(m.workspaces) {
		return m.workspaces[n-1], n - 1
	}
	return nil, -1
}

// resolvePaneLocked matches Herdr 0.9.5 semantics: workspace aliases are
// positional ("1", "+1", "01", "w_1"), while hyphenated pane suffixes ("w2-2",
// "+1-2", "w_1-2", "w2-+2") address the stable public pane number ("p2").
func (m *shiftedHerdrMock) resolvePaneLocked(id string) (*shiftedMockWorkspace, string, int) {
	for _, w := range m.workspaces {
		for pi, p := range w.panes {
			if p == id {
				return w, p, pi
			}
		}
	}
	if wsPart, pPart, ok := strings.Cut(id, ":"); ok && wsPart != "" && pPart != "" {
		if len(pPart) < 2 || pPart[0] != 'p' || !isCanonicalUint(pPart[1:]) {
			return nil, "", -1
		}
		if w, _ := m.resolveWSLocked(wsPart); w != nil {
			want := w.id + ":" + pPart
			for pi, p := range w.panes {
				if p == want {
					return w, p, pi
				}
			}
		}
		return nil, "", -1
	}
	if wsPart, numStr, ok := strings.Cut(id, "-"); ok && wsPart != "" {
		paneNum, ok := parseHerdrPositiveUint(numStr)
		if !ok {
			return nil, "", -1
		}
		if w, _ := m.resolveWSLocked(wsPart); w != nil {
			want := w.id + ":p" + strconv.Itoa(paneNum)
			for pi, p := range w.panes {
				if p == want {
					return w, p, pi
				}
			}
		}
	}
	return nil, "", -1
}

func (m *shiftedHerdrMock) hasRouterLocked() (string, string, bool) {
	for _, w := range m.workspaces {
		for _, p := range w.panes {
			if p == m.routerPane {
				return w.id, p, true
			}
		}
	}
	return "", "", false
}

func (m *shiftedHerdrMock) remainingPanes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, w := range m.workspaces {
		out = append(out, w.panes...)
	}
	return out
}

func (m *shiftedHerdrMock) runBeforeClose() {
	m.mu.Lock()
	hook := m.beforeClose
	m.beforeClose = nil
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
}

func (m *shiftedHerdrMock) closedCallList() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.closedCalls...)
}

func (m *shiftedHerdrMock) startInFlightSuperState(t *testing.T, sp *Super) chan superView {
	t.Helper()
	m.mu.Lock()
	m.holdFirst = make(chan struct{})
	m.firstIn = make(chan struct{})
	m.mu.Unlock()
	ch := make(chan superView, 1)
	go func() { ch <- sp.s.superState(t.Context()) }()
	select {
	case <-m.firstIn:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight agent.list did not start")
	}
	return ch
}

func (m *shiftedHerdrMock) dial(ctx context.Context) (net.Conn, error) {
	c1, c2 := net.Pipe()
	go func() {
		defer c2.Close()
		sc := bufio.NewScanner(c2)
		if !sc.Scan() {
			return
		}
		var req struct {
			ID     string         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(sc.Bytes(), &req)
		writeOK := func(res any) {
			b, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": res})
			_, _ = c2.Write(append(b, '\n'))
		}
		writeErr := func(code, msg string) {
			b, _ := json.Marshal(map[string]any{"id": req.ID, "error": map[string]any{"code": code, "message": msg}})
			_, _ = c2.Write(append(b, '\n'))
		}
		switch req.Method {
		case "workspace.get":
			if m.eofNextWSGet.CompareAndSwap(true, false) {
				return // close c2 immediately to deliver io.EOF
			}
			m.mu.Lock()
			if !m.supportGet {
				m.mu.Unlock()
				writeErr("unknown_method", "unsupported")
				return
			}
			id, _ := req.Params["workspace_id"].(string)
			w, idx := m.resolveWSLocked(id)
			m.mu.Unlock()
			if w == nil {
				writeErr("workspace_not_found", "workspace "+id+" not found")
				return
			}
			writeOK(map[string]any{"workspace": map[string]any{"workspace_id": w.id, "number": idx + 1}})
		case "pane.get":
			if m.eofNextPaneGet.CompareAndSwap(true, false) {
				return // close c2 immediately to deliver io.EOF
			}
			m.mu.Lock()
			if !m.supportGet {
				m.mu.Unlock()
				writeErr("unknown_method", "unsupported")
				return
			}
			id, _ := req.Params["pane_id"].(string)
			w, p, _ := m.resolvePaneLocked(id)
			m.mu.Unlock()
			if w == nil {
				writeErr("pane_not_found", "pane "+id+" not found")
				return
			}
			writeOK(map[string]any{"pane": map[string]any{"pane_id": p, "workspace_id": w.id}})
		case "workspace.close":
			m.runBeforeClose()
			m.mu.Lock()
			id, _ := req.Params["workspace_id"].(string)
			closeGroup, _ := req.Params["close_group"].(bool)
			w, idx := m.resolveWSLocked(id)
			if w == nil {
				m.mu.Unlock()
				writeErr("workspace_not_found", "workspace "+id+" not found")
				return
			}
			m.closedCalls = append(m.closedCalls, "workspace.close:"+id)
			if closeGroup {
				m.workspaces = nil
			} else {
				m.workspaces = append(m.workspaces[:idx], m.workspaces[idx+1:]...)
			}
			m.mu.Unlock()
			writeOK(map[string]any{"type": "ok"})
		case "pane.close":
			m.runBeforeClose()
			m.mu.Lock()
			id, _ := req.Params["pane_id"].(string)
			w, _, pi := m.resolvePaneLocked(id)
			if w == nil {
				m.mu.Unlock()
				writeErr("pane_not_found", "pane "+id+" not found")
				return
			}
			m.closedCalls = append(m.closedCalls, "pane.close:"+id)
			w.panes = append(w.panes[:pi], w.panes[pi+1:]...)
			m.mu.Unlock()
			writeOK(map[string]any{"type": "ok"})
		case "agent.list":
			m.mu.Lock()
			wsID, paneID, alive := m.hasRouterLocked()
			hold := m.holdFirst
			firstIn := m.firstIn
			m.mu.Unlock()
			if hold != nil && m.firstHeld.CompareAndSwap(false, true) {
				close(firstIn)
				select {
				case <-hold:
				case <-ctx.Done():
					return
				}
			}
			if d := time.Duration(m.delay.Load()); d > 0 {
				timer := time.NewTimer(d)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
			}
			agents := []map[string]any{}
			if alive {
				agents = append(agents, map[string]any{
					"pane_id": paneID, "workspace_id": wsID, "cwd": m.home,
					"name": routerName, "agent": "claude", "agent_status": "working",
				})
			}
			writeOK(map[string]any{"agents": agents})
		default:
			writeOK(map[string]any{})
		}
	}()
	return c1, nil
}

func setupShiftedAliasEnv(t *testing.T, mock *shiftedHerdrMock) *Super {
	t.Helper()
	sp, _, _ := newPendingTestEnv(t)
	sp.rsync.machine = "node-a"
	sp.rsync.dir = mock.home
	sp.mu.Lock()
	sp.setRouterOn("node-a", "")
	sp.mu.Unlock()
	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = newFakeHerdr(t).dial
	addOnlineRemoteMachine(sp.s.herdr, "node-a", mock.home, mock.dial)
	if v := sp.s.superState(t.Context()); !v.Router.Alive || v.Router.PaneID != mock.routerPane+"@node-a" {
		t.Fatalf("warm router = %+v, want alive %s@node-a", v.Router, mock.routerPane)
	}
	return sp
}

func TestSuperStateShiftedNumericWorkspaceCloseAfterDeletingW1(t *testing.T) {
	for _, tc := range []struct {
		name      string
		method    string
		params    map[string]any
		wantCall  string
		wantAlive bool
	}{
		{name: "ws_1_closes_w2", method: "workspace.close", params: map[string]any{"workspace_id": "1@node-a"}, wantCall: "workspace.close:w2", wantAlive: false},
		{name: "ws_+1_closes_w2", method: "workspace.close", params: map[string]any{"workspace_id": "+1@node-a"}, wantCall: "workspace.close:w2", wantAlive: false},
		{name: "ws_w_1_closes_w2", method: "workspace.close", params: map[string]any{"workspace_id": "w_1@node-a"}, wantCall: "workspace.close:w2", wantAlive: false},
		{name: "ws_01_closes_w2", method: "workspace.close", params: map[string]any{"workspace_id": "01@node-a"}, wantCall: "workspace.close:w2", wantAlive: false},
		{name: "pane_+1:p1_closes_w2_p1", method: "pane.close", params: map[string]any{"pane_id": "+1:p1@node-a"}, wantCall: "pane.close:w2:p1", wantAlive: false},
		{name: "pane_w_1:p1_closes_w2_p1", method: "pane.close", params: map[string]any{"pane_id": "w_1:p1@node-a"}, wantCall: "pane.close:w2:p1", wantAlive: false},
		{name: "ws_2_closes_w3_preserves_w2", method: "workspace.close", params: map[string]any{"workspace_id": "2@node-a"}, wantCall: "workspace.close:w3", wantAlive: true},
		{name: "ws_+2_closes_w3_preserves_w2", method: "workspace.close", params: map[string]any{"workspace_id": "+2@node-a"}, wantCall: "workspace.close:w3", wantAlive: true},
		{name: "ws_w_2_closes_w3_preserves_w2", method: "workspace.close", params: map[string]any{"workspace_id": "w_2@node-a"}, wantCall: "workspace.close:w3", wantAlive: true},
		{name: "pane_w_2:p1_closes_w3_p1_preserves_w2", method: "pane.close", params: map[string]any{"pane_id": "w_2:p1@node-a"}, wantCall: "pane.close:w3:p1", wantAlive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := newShiftedHerdrMock(t.TempDir())
			sp := setupShiftedAliasEnv(t, mock)

			inflightDone := mock.startInFlightSuperState(t, sp)
			if err := sp.s.herdr.Call(t.Context(), tc.method, tc.params, nil); err != nil {
				t.Fatalf("%s(%v) failed: %v", tc.method, tc.params, err)
			}
			sp.mu.Lock()
			_, stillCached := sp.cachedRouterLiveLocked(time.Now())
			sp.mu.Unlock()
			if stillCached != tc.wantAlive {
				t.Fatalf("after %s(%v) cachedRouterLive=%v, want %v", tc.method, tc.params, stillCached, tc.wantAlive)
			}
			close(mock.holdFirst)

			if inFlight := <-inflightDone; inFlight.Router.Alive != tc.wantAlive {
				t.Fatalf("in-flight router after %s(%v) = %+v, want alive=%v", tc.method, tc.params, inFlight.Router, tc.wantAlive)
			}
			mock.delay.Store(int64(2200 * time.Millisecond))
			if afterTimeout := sp.s.superState(t.Context()); afterTimeout.Router.Alive != tc.wantAlive {
				t.Fatalf("2.2s timeout router after %s(%v) = %+v, want alive=%v", tc.method, tc.params, afterTimeout.Router, tc.wantAlive)
			}
			if gotCalls := mock.closedCallList(); len(gotCalls) != 1 || gotCalls[0] != tc.wantCall {
				t.Fatalf("closedCalls = %v, want [%s]", gotCalls, tc.wantCall)
			}
		})
	}
}

func TestSuperStatePositionalAliasGetEOFConcurrentShiftInvalidatesSafely(t *testing.T) {
	// w1 deleted; w2 and w3 exist; Router lives in w3:p1@node-a.
	// get hits EOF, then another client deletes w2 before close runs so "+1"/"w_1"
	// actually closes w3. Hub must forward the original alias and machine-invalidate
	// node-a so pre-close in-flight replies and warm fallback never resurrect w3:p1.
	for _, tc := range []struct {
		name      string
		method    string
		params    map[string]any
		wantCall  string
		eofWSGet  bool
		eofPGet   bool
		noGetSupp bool
	}{
		{name: "ws_+1_eof_concurrent_w2_closed", method: "workspace.close", params: map[string]any{"workspace_id": "+1@node-a"}, wantCall: "workspace.close:+1", eofWSGet: true},
		{name: "ws_w_1_eof_concurrent_w2_closed", method: "workspace.close", params: map[string]any{"workspace_id": "w_1@node-a"}, wantCall: "workspace.close:w_1", eofWSGet: true},
		{name: "ws_1_unsupported_get_concurrent_w2_closed", method: "workspace.close", params: map[string]any{"workspace_id": "1@node-a"}, wantCall: "workspace.close:1", noGetSupp: true},
		{name: "pane_+1:p1_eof_concurrent_w2_closed", method: "pane.close", params: map[string]any{"pane_id": "+1:p1@node-a"}, wantCall: "pane.close:+1:p1", eofPGet: true},
		{name: "pane_w_1-1_eof_concurrent_w2_closed", method: "pane.close", params: map[string]any{"pane_id": "w_1-1@node-a"}, wantCall: "pane.close:w_1-1", eofPGet: true},
		{name: "close_group_invalidates_target_machine", method: "workspace.close", params: map[string]any{"workspace_id": "w2@node-a", "close_group": true}, wantCall: "workspace.close:w2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := newShiftedHerdrMock(t.TempDir())
			mock.routerPane = "w3:p1"
			mock.supportGet = !tc.noGetSupp
			sp := setupShiftedAliasEnv(t, mock)

			if tc.wantCall != "workspace.close:w2" {
				// Simulate another client closing w2 right before the forwarded alias close runs.
				mock.mu.Lock()
				mock.beforeClose = func() {
					mock.mu.Lock()
					if len(mock.workspaces) > 0 && mock.workspaces[0].id == "w2" {
						mock.workspaces = mock.workspaces[1:]
					}
					mock.mu.Unlock()
				}
				mock.mu.Unlock()
			}
			inflightDone := mock.startInFlightSuperState(t, sp)

			mock.eofNextWSGet.Store(tc.eofWSGet)
			mock.eofNextPaneGet.Store(tc.eofPGet)
			if err := sp.s.herdr.Call(t.Context(), tc.method, tc.params, nil); err != nil {
				t.Fatalf("%s(%v) failed: %v", tc.method, tc.params, err)
			}
			sp.mu.Lock()
			_, stillCached := sp.cachedRouterLiveLocked(time.Now())
			sp.mu.Unlock()
			if stillCached {
				t.Fatalf("cachedRouterLive remained valid after %s(%v) with concurrent shift", tc.method, tc.params)
			}
			close(mock.holdFirst)

			if inFlight := <-inflightDone; inFlight.Router.Alive || inFlight.Router.Status != "asleep" {
				t.Fatalf("in-flight router after %s(%v) = %+v, want asleep", tc.method, tc.params, inFlight.Router)
			}
			mock.delay.Store(int64(2200 * time.Millisecond))
			if afterTimeout := sp.s.superState(t.Context()); afterTimeout.Router.Alive || afterTimeout.Router.Status != "asleep" {
				t.Fatalf("2.2s timeout router after %s(%v) = %+v, want asleep", tc.method, tc.params, afterTimeout.Router)
			}
			if gotCalls := mock.closedCallList(); len(gotCalls) != 1 || gotCalls[0] != tc.wantCall {
				t.Fatalf("closedCalls = %v, want [%s]", gotCalls, tc.wantCall)
			}
			if rem := mock.remainingPanes(); len(rem) != 0 {
				t.Fatalf("expected w3:p1 closed, remaining = %v", rem)
			}
		})
	}
}

func TestSuperStatePaneHoleEOFNeverClosesWrongPane(t *testing.T) {
	// w2 has [w2:p3, w2:p2] (p1 deleted, reverse list order as seen in Herdr 0.9.5).
	for _, tc := range []struct {
		name        string
		paneArg     string
		routerPane  string
		wantErr     bool
		wantCached  bool
		wantAlive   bool
		wantKept    []string
		wantGone    string
	}{
		{name: "w2-2_closes_p2_keeps_p3_router_warm", paneArg: "w2-2@node-a", routerPane: "w2:p3", wantCached: true, wantAlive: true, wantKept: []string{"w2:p3", "w3:p1"}, wantGone: "w2:p2"},
		{name: "w2-2_closes_p2_router_keeps_p3", paneArg: "w2-2@node-a", routerPane: "w2:p2", wantCached: false, wantAlive: false, wantKept: []string{"w2:p3", "w3:p1"}, wantGone: "w2:p2"},
		{name: "w_1-2_closes_p2_keeps_p3_in_herdr", paneArg: "w_1-2@node-a", routerPane: "w2:p3", wantCached: false, wantAlive: true, wantKept: []string{"w2:p3", "w3:p1"}, wantGone: "w2:p2"},
		{name: "+1-2_closes_p2_router_keeps_p3", paneArg: "+1-2@node-a", routerPane: "w2:p2", wantCached: false, wantAlive: false, wantKept: []string{"w2:p3", "w3:p1"}, wantGone: "w2:p2"},
		{name: "w2-1_missing_p1_returns_not_found_keeps_both", paneArg: "w2-1@node-a", routerPane: "w2:p2", wantErr: true, wantCached: true, wantAlive: true, wantKept: []string{"w2:p3", "w2:p2", "w3:p1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := newShiftedHerdrMock(t.TempDir())
			mock.workspaces[0].panes = []string{"w2:p3", "w2:p2"}
			mock.routerPane = tc.routerPane
			sp := setupShiftedAliasEnv(t, mock)

			mock.eofNextPaneGet.Store(true)
			err := sp.s.herdr.Call(t.Context(), "pane.close", map[string]any{"pane_id": tc.paneArg}, nil)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("pane.close(%s) = nil, want pane_not_found", tc.paneArg)
				}
			} else if err != nil {
				t.Fatalf("pane.close(%s) failed: %v", tc.paneArg, err)
			}

			remaining := mock.remainingPanes()
			for _, p := range tc.wantKept {
				if !slices.Contains(remaining, p) {
					t.Fatalf("pane %s was wrongly closed; remaining = %v", p, remaining)
				}
			}
			if tc.wantGone != "" && slices.Contains(remaining, tc.wantGone) {
				t.Fatalf("pane %s was not closed; remaining = %v", tc.wantGone, remaining)
			}
			if !tc.wantErr {
				rawLocal, _ := split(tc.paneArg)
				if gotCalls := mock.closedCallList(); len(gotCalls) != 1 || gotCalls[0] != "pane.close:"+rawLocal {
					t.Fatalf("closedCalls = %v, want [pane.close:%s]", gotCalls, rawLocal)
				}
			}
			sp.mu.Lock()
			_, stillCached := sp.cachedRouterLiveLocked(time.Now())
			sp.mu.Unlock()
			if stillCached != tc.wantCached {
				t.Fatalf("after pane.close(%s) cachedRouterLive=%v, want %v", tc.paneArg, stillCached, tc.wantCached)
			}
			mock.delay.Store(int64(2200 * time.Millisecond))
			v := sp.s.superState(t.Context())
			if v.Router.Alive != tc.wantAlive {
				t.Fatalf("after pane.close(%s) router = %+v, want alive=%v", tc.paneArg, v.Router, tc.wantAlive)
			}
		})
	}
}
