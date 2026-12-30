package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func addOnlineRemoteMachine(h *Herdr, id, home string, dial func(context.Context) (net.Conn, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.remote[id] = &Machine{
		ID:     id,
		Name:   id,
		Home:   home,
		Online: true,
		conn:   &herdrConn{dial: dial},
		snap:   &listSnap{},
	}
}

func TestSuperStateMultiNodePartialResponsePreservesSlowRouter(t *testing.T) {
	t.Parallel()
	sp, _, _ := newPendingTestEnv(t)
	remoteHome := t.TempDir()
	sp.rsync.machine = "node-a"
	sp.rsync.dir = remoteHome
	sp.mu.Lock()
	sp.setRouterOn("node-a", "")
	sp.mu.Unlock()

	var remoteDelay atomic.Int64
	var remoteHasRouter atomic.Bool
	remoteHasRouter.Store(true)

	sp.s.herdr = newHerdr("", "test", sp.dir)
	// Hub local machine answers immediately with no agents.
	sp.s.herdr.local.conn.dial = newFakeHerdr(t).dial
	// Remote node-a hosts the Router.
	addOnlineRemoteMachine(sp.s.herdr, "node-a", remoteHome, func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			sc := bufio.NewScanner(c2)
			if !sc.Scan() {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			if d := time.Duration(remoteDelay.Load()); d > 0 {
				timer := time.NewTimer(d)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
			}
			agents := []map[string]any{}
			if remoteHasRouter.Load() {
				agents = append(agents, map[string]any{
					"pane_id": "w0:p1", "workspace_id": "w0", "cwd": sp.routerCwd("node-a"),
					"name": routerName, "agent": "claude", "agent_status": "working",
				})
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"agents": agents}})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	})

	// 1. Warm up: both machines answer fast, confirming working Router on node-a.
	warm := sp.s.superState(t.Context())
	if !warm.Router.Alive || warm.Router.Status != "working" || warm.Router.PaneID != "w0:p1@node-a" {
		t.Fatalf("warm multi-node Router = %+v, want alive working w0:p1@node-a", warm.Router)
	}

	// 2. Local answers immediately, remote node-a takes 2.2s (> 2s warm budget):
	// partial response from hub must NOT clear cached Router or report asleep.
	remoteDelay.Store(int64(2200 * time.Millisecond))
	start := time.Now()
	partial := sp.s.superState(t.Context())
	elapsed := time.Since(start)
	if elapsed > superLiveAgentsTimeout+800*time.Millisecond {
		t.Fatalf("partial multi-node superState took %s, want <= ~%s", elapsed, superLiveAgentsTimeout)
	}
	if !partial.Router.Alive || partial.Router.Status != "working" || partial.Router.PaneID != "w0:p1@node-a" {
		t.Fatalf("partial multi-node response misreported Router: %+v", partial.Router)
	}

	// 3. When node-a actually answers with no Router, superState confirms asleep.
	remoteDelay.Store(0)
	remoteHasRouter.Store(false)
	gone := sp.s.superState(t.Context())
	if gone.Router.Alive || gone.Router.Status != "asleep" {
		t.Fatalf("confirmed absent remote Router = %+v, want alive=false status=asleep", gone.Router)
	}
}

func TestSuperStateInvalidatesRouterCacheOnCloseSwitchAndStaleReply(t *testing.T) {
	t.Parallel()
	sp, _, _ := newPendingTestEnv(t)
	routerDir := sp.routerDir()

	// mode: 0 = alive local router "old:p1", 1 = immediate dial error, 2 = hang until ctx.Done()
	var listMode atomic.Int32
	var listStarted chan struct{}
	var releaseList chan struct{}
	var gateActive atomic.Bool

	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			sc := bufio.NewScanner(c2)
			if !sc.Scan() {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			if req.Method == "workspace.get" {
				resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"workspace": map[string]any{"workspace_id": "old"}}})
				_, _ = c2.Write(append(resp, '\n'))
				return
			}
			if req.Method == "workspace.close" {
				resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{}})
				_, _ = c2.Write(append(resp, '\n'))
				return
			}
			if gateActive.Load() {
				select {
				case listStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseList:
				case <-ctx.Done():
					return
				}
			}
			switch listMode.Load() {
			case 1:
				return // close pipe immediately -> read error
			case 2:
				<-ctx.Done()
				return
			}
			agents := []map[string]any{{
				"pane_id": "old:p1", "workspace_id": "old", "cwd": routerDir,
				"name": routerName, "agent": "claude", "agent_status": "idle",
			}}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"agents": agents}})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	}

	// Confirm local Router "old:p1".
	v0 := sp.s.superState(t.Context())
	if !v0.Router.Alive || v0.Router.PaneID != "old:p1" {
		t.Fatalf("initial Router = %+v, want alive old:p1", v0.Router)
	}

	// A. Immediate list error (non-timeout) must never serve cached Router.
	listMode.Store(1)
	if vErr := sp.s.superState(t.Context()); vErr.Router.Alive {
		t.Fatalf("immediate list error served stale Router: %+v", vErr.Router)
	}

	// Re-confirm, close workspace via Herdr.Call, then fail list 3 times -> must stay asleep.
	listMode.Store(0)
	if v1 := sp.s.superState(t.Context()); !v1.Router.Alive {
		t.Fatalf("re-confirm Router failed: %+v", v1.Router)
	}
	if err := sp.s.herdr.Call(t.Context(), "workspace.close", map[string]any{"workspace_id": "old"}, nil); err != nil {
		t.Fatalf("workspace.close failed: %v", err)
	}
	sp.mu.Lock()
	if _, ok := sp.cachedRouterLiveLocked(time.Now()); ok {
		sp.mu.Unlock()
		t.Fatal("routerLiveCache remained valid after workspace.close")
	}
	sp.mu.Unlock()
	listMode.Store(1)
	for i := range 3 {
		v := sp.s.superState(t.Context())
		if v.Router.Alive || v.Router.PaneID != "" {
			t.Fatalf("after workspace.close call %d returned ghost Router: %+v", i, v.Router)
		}
	}

	// B. Re-confirm, switch machine via setRouterOn("node-b", ""), then fail/timeout list -> must not attach old:p1 to node-b.
	listMode.Store(0)
	if v2 := sp.s.superState(t.Context()); !v2.Router.Alive {
		t.Fatalf("re-confirm before switch failed: %+v", v2.Router)
	}
	sp.mu.Lock()
	sp.setRouterOn("node-b", "")
	sp.mu.Unlock()
	listMode.Store(1)
	vSwitched := sp.s.superState(t.Context())
	if vSwitched.Router.Alive || vSwitched.Router.PaneID != "" {
		t.Fatalf("after setRouterOn switch returned ghost pane on new machine: %+v", vSwitched.Router)
	}

	// C. Late agent.list reply from an older launch identity must be discarded.
	sp.mu.Lock()
	sp.setRouterOn("", "")
	sp.mu.Unlock()
	listMode.Store(0)
	listStarted = make(chan struct{}, 1)
	releaseList = make(chan struct{})
	gateActive.Store(true)
	doneLate := make(chan struct{})
	go func() {
		defer close(doneLate)
		_ = sp.liveAgentsDetailed(t.Context())
	}()
	select {
	case <-listStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("late agent.list did not start")
	}
	// Change Router target while the old agent.list is in flight.
	sp.mu.Lock()
	sp.setRouterOn("node-c", "")
	sp.mu.Unlock()
	close(releaseList)
	<-doneLate
	gateActive.Store(false)

	sp.mu.Lock()
	if sp.lastRouterLive != nil {
		sp.mu.Unlock()
		t.Fatalf("late reply from old identity polluted lastRouterLive: %+v", sp.lastRouterLive)
	}
	// D. Expired cache past TTL must not be returned.
	sp.lastRouterLive = &routerLiveCache{
		agent: liveAgent{Pane: "old:p1@node-c", Status: "idle", Kind: "claude"},
		machine: "node-c", name: routerName, gen: sp.routerCacheGen,
		closeSeq: sp.herdrMachineCloseSeq("node-c"), at: time.Now().Add(-routerLiveCacheTTL - time.Second),
	}
	_, fresh := sp.cachedRouterLiveLocked(time.Now())
	sp.mu.Unlock()
	if fresh {
		t.Fatal("expired routerLiveCache must not be reused")
	}
}

func TestSuperStateCloseClearsWatchSnapAndRejectsPreCloseDirectReply(t *testing.T) {
	t.Parallel()
	sp, _, _ := newPendingTestEnv(t)
	remoteHome := t.TempDir()
	sp.rsync.machine = "node-a"
	sp.rsync.dir = remoteHome
	sp.mu.Lock()
	sp.setRouterOn("node-a", "")
	sp.mu.Unlock()

	var remoteDelay atomic.Int64
	var remoteHasRouter atomic.Bool
	remoteHasRouter.Store(true)

	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = newFakeHerdr(t).dial
	addOnlineRemoteMachine(sp.s.herdr, "node-a", remoteHome, func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			sc := bufio.NewScanner(c2)
			if !sc.Scan() {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			if req.Method == "workspace.get" {
				resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"workspace": map[string]any{"workspace_id": "old"}}})
				_, _ = c2.Write(append(resp, '\n'))
				return
			}
			if req.Method == "workspace.close" {
				resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{}})
				_, _ = c2.Write(append(resp, '\n'))
				return
			}
			if d := time.Duration(remoteDelay.Load()); d > 0 {
				timer := time.NewTimer(d)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
			}
			agents := []map[string]any{}
			if remoteHasRouter.Load() {
				agents = append(agents, map[string]any{
					"pane_id": "old:p1", "workspace_id": "old", "cwd": remoteHome,
					"name": routerName, "agent": "claude", "agent_status": "working",
				})
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"agents": agents}})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	})

	// 1. Pre-warm remote Router and populate a watch listSnap with old:p1@node-a.
	warm := sp.s.superState(t.Context())
	if !warm.Router.Alive || warm.Router.PaneID != "old:p1@node-a" {
		t.Fatalf("warm remote Router = %+v, want alive old:p1@node-a", warm.Router)
	}
	staleList, _ := json.Marshal(map[string]any{
		"agents": []map[string]any{{
			"pane_id": "old:p1@node-a", "workspace_id": "old@node-a", "cwd": remoteHome,
			"name": routerName, "agent": "claude", "agent_status": "working",
		}},
	})
	sp.s.herdr.mu.RLock()
	mc := sp.s.herdr.remote["node-a"]
	sp.s.herdr.mu.RUnlock()
	mc.snap.set(map[string]json.RawMessage{"agent.list": staleList})

	// 2. Close remote Router workspace; node-a now has no Router and takes 2.2s to answer.
	preCloseAt := time.Now().Add(-100 * time.Millisecond)
	remoteHasRouter.Store(false)
	remoteDelay.Store(int64(2200 * time.Millisecond))
	if err := sp.s.herdr.Call(t.Context(), "workspace.close", map[string]any{"workspace_id": "old@node-a"}, nil); err != nil {
		t.Fatalf("workspace.close remote failed: %v", err)
	}
	// Watch snap must have been cleared by workspace.close; snapshot must wait for live empty list (not refill old:p1).
	afterClose := sp.s.superState(t.Context())
	if afterClose.Router.Alive || afterClose.Router.PaneID != "" {
		t.Fatalf("after remote workspace.close returned ghost Router: %+v", afterClose.Router)
	}

	// 3. Even if a pre-close watch snapshot timestamp is injected, it must be rejected by closeAt.
	mc.snap.mu.Lock()
	mc.snap.lists = map[string]json.RawMessage{"agent.list": staleList}
	mc.snap.at = preCloseAt
	mc.snap.mu.Unlock()
	afterPreCloseSnap := sp.s.superState(t.Context())
	if afterPreCloseSnap.Router.Alive || afterPreCloseSnap.Router.PaneID != "" {
		t.Fatalf("pre-close watch snapshot refilled Router: %+v", afterPreCloseSnap.Router)
	}
	mc.snap.clear()
}

func TestSuperStateTargetEOFWithSlowPeerAndInFlightCloseDirectReply(t *testing.T) {
	t.Parallel()
	sp, _, _ := newPendingTestEnv(t)
	routerDir := sp.routerDir()

	var localMode atomic.Int32 // 0 = alive old:p1, 1 = immediate EOF, 2 = gate on in-flight close
	var peerSlow atomic.Bool
	inFlightStarted := make(chan struct{}, 1)
	releaseInFlight := make(chan struct{})

	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			sc := bufio.NewScanner(c2)
			if !sc.Scan() {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			if req.Method == "workspace.get" {
				resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"workspace": map[string]any{"workspace_id": "old"}}})
				_, _ = c2.Write(append(resp, '\n'))
				return
			}
			if req.Method == "workspace.close" {
				resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{}})
				_, _ = c2.Write(append(resp, '\n'))
				return
			}
			mode := localMode.Load()
			if req.Method != "agent.list" {
				mode = 0 // a pane.read left over from the last view must not open the gate
			}
			switch mode {
			case 1:
				return // immediate EOF on target machine
			case 2:
				select {
				case inFlightStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseInFlight:
				case <-ctx.Done():
					return
				}
			}
			agents := []map[string]any{{
				"pane_id": "old:p1", "workspace_id": "old", "cwd": routerDir,
				"name": routerName, "agent": "claude", "agent_status": "working",
			}}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"agents": agents}})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	}
	addOnlineRemoteMachine(sp.s.herdr, "peer-slow", t.TempDir(), func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			sc := bufio.NewScanner(c2)
			if !sc.Scan() {
				return
			}
			var req struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			if peerSlow.Load() {
				timer := time.NewTimer(2200 * time.Millisecond)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"agents": []any{}}})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	})

	// Warm local Router.
	if v := sp.s.superState(t.Context()); !v.Router.Alive || v.Router.PaneID != "old:p1" {
		t.Fatalf("warm local Router = %+v", v.Router)
	}

	// 1. Target (local) immediately EOFs while unrelated peer-slow hangs 2.2s -> must NOT reuse cached Router.
	localMode.Store(1)
	peerSlow.Store(true)
	vEOF := sp.s.superState(t.Context())
	if vEOF.Router.Alive || vEOF.Router.PaneID != "" {
		t.Fatalf("target EOF with slow peer reused stale Router: %+v", vEOF.Router)
	}

	// 2. Re-warm, block local agent.list until workspace.close completes, then release old:p1 ->
	// current direct response MUST discard old:p1 and report asleep.
	peerSlow.Store(false)
	localMode.Store(0)
	if v := sp.s.superState(t.Context()); !v.Router.Alive {
		t.Fatalf("re-warm failed: %+v", v.Router)
	}
	localMode.Store(2)
	viewCh := make(chan superView, 1)
	go func() {
		viewCh <- sp.s.superState(t.Context())
	}()
	select {
	case <-inFlightStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight agent.list did not start")
	}
	if err := sp.s.herdr.Call(t.Context(), "workspace.close", map[string]any{"workspace_id": "old"}, nil); err != nil {
		t.Fatalf("workspace.close failed: %v", err)
	}
	close(releaseInFlight)
	vDirect := <-viewCh
	if vDirect.Router.Alive || vDirect.Router.PaneID != "" {
		t.Fatalf("in-flight pre-close agent.list leaked old:p1 in direct response: %+v", vDirect.Router)
	}
}
