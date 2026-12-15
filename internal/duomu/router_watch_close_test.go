package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSuperStateLateWatchFrameAfterCloseNeverResurrectsRouter(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		params map[string]any
	}{
		{name: "workspace_close_canonical", method: "workspace.close", params: map[string]any{"workspace_id": "w1@node-a"}},
		{name: "pane_close_canonical", method: "pane.close", params: map[string]any{"pane_id": "w1:p1@node-a"}},
		{name: "workspace_close_legacy_alias", method: "workspace.close", params: map[string]any{"workspace_id": "1@node-a"}},
		{name: "pane_close_legacy_alias", method: "pane.close", params: map[string]any{"pane_id": "w1-1@node-a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sp, _, _ := newPendingTestEnv(t)
			remoteHome := t.TempDir()
			sp.rsync.machine = "node-a"
			sp.rsync.dir = remoteHome
			sp.mu.Lock()
			sp.setRouterOn("node-a", "")
			sp.mu.Unlock()

			var remoteHasRouter atomic.Bool
			remoteHasRouter.Store(true)
			var remoteDelay atomic.Int64

			// Track each watch HTTP connection opened by Hub's real watch() loop.
			var connCount atomic.Int32
			conn1Opened := make(chan struct{}, 1)
			conn1Cancelled := make(chan struct{}, 1)
			conn2Opened := make(chan struct{}, 1)
			conn2Frames := make(chan []byte, 4)

			watchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fl, ok := w.(http.Flusher)
				if !ok {
					http.Error(w, "no flusher", 500)
					return
				}
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.WriteHeader(200)
				fl.Flush()
				idx := connCount.Add(1)
				if idx == 1 {
					select {
					case conn1Opened <- struct{}{}:
					default:
					}
					<-r.Context().Done()
					select {
					case conn1Cancelled <- struct{}{}:
					default:
					}
					return
				}
				if idx == 2 {
					select {
					case conn2Opened <- struct{}{}:
					default:
					}
				}
				for {
					select {
					case <-r.Context().Done():
						return
					case frame := <-conn2Frames:
						_, _ = w.Write(frame)
						fl.Flush()
					}
				}
			}))
			t.Cleanup(watchSrv.Close)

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
					switch req.Method {
					case "workspace.get":
						resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{
							"workspace": map[string]any{"workspace_id": "w1", "number": 1},
						}})
						_, _ = c2.Write(append(resp, '\n'))
						return
					case "pane.get":
						resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{
							"pane": map[string]any{"pane_id": "w1:p1", "workspace_id": "w1"},
						}})
						_, _ = c2.Write(append(resp, '\n'))
						return
					case "workspace.close", "pane.close":
						remoteHasRouter.Store(false)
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
							"pane_id": "w1:p1", "workspace_id": "w1", "cwd": remoteHome,
							"name": routerName, "agent": "claude", "agent_status": "working",
						})
					}
					resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"agents": agents}})
					_, _ = c2.Write(append(resp, '\n'))
				}()
				return c1, nil
			})

			sp.s.herdr.mu.RLock()
			mc := sp.s.herdr.remote["node-a"]
			sp.s.herdr.mu.RUnlock()
			mc.client = &http.Client{
				Transport: &http.Transport{
					DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
						return (&net.Dialer{}).DialContext(ctx, network, watchSrv.Listener.Addr().String())
					},
				},
			}

			watchCtx, cancelWatch := context.WithCancel(t.Context())
			watchDone := make(chan struct{})
			go func() {
				defer close(watchDone)
				sp.s.herdr.watch(watchCtx, mc)
			}()
			t.Cleanup(func() {
				cancelWatch()
				<-watchDone
			})

			select {
			case <-conn1Opened:
			case <-time.After(2 * time.Second):
				t.Fatal("initial watch stream did not open")
			}

			// Capture the pre-close connection generation before close.
			mc.snap.mu.Lock()
			preCloseGen := mc.snap.minGen
			mc.snap.mu.Unlock()

			// 1. Confirm Router running before close.
			if v := sp.s.superState(t.Context()); !v.Router.Alive || v.Router.PaneID != "w1:p1@node-a" {
				t.Fatalf("warm Router = %+v, want alive w1:p1@node-a", v.Router)
			}

			// 2. Close remote Router (canonical or legacy alias): pre-close watch conn1 must cancel
			// immediately and watch() must open a fresh post-close conn2.
			if err := sp.s.herdr.Call(t.Context(), tc.method, tc.params, nil); err != nil {
				t.Fatalf("%s failed: %v", tc.method, err)
			}
			select {
			case <-conn1Cancelled:
			case <-time.After(2 * time.Second):
				t.Fatalf("pre-close watch stream was not cancelled after %s", tc.method)
			}
			select {
			case <-conn2Opened:
			case <-time.After(2 * time.Second):
				t.Fatalf("post-close watch stream did not reconnect immediately after %s", tc.method)
			}
			if v := sp.s.superState(t.Context()); v.Router.Alive {
				t.Fatalf("after %s direct list should report asleep, got %+v", tc.method, v.Router)
			}

			// 3. A pre-close frame from preCloseGen arriving at ANY time (no TTL limit) is rejected.
			staleAgentList, _ := json.Marshal(map[string]any{
				"agents": []map[string]any{{
					"pane_id": "w1:p1@node-a", "workspace_id": "w1@node-a", "cwd": remoteHome,
					"name": routerName, "agent": "claude", "agent_status": "working",
				}},
			})
			if _, accepted := mc.snap.setFor(preCloseGen, map[string]json.RawMessage{"agent.list": staleAgentList}); accepted {
				t.Fatalf("stale pre-close watch frame (gen %d) was wrongly accepted after %s", preCloseGen, tc.method)
			}
			if v := sp.s.superState(t.Context()); v.Router.Alive || v.Router.PaneID != "" {
				t.Fatalf("late pre-close frame resurrected Router after %s: %+v", tc.method, v.Router)
			}

			// 4. Subsequent slow 2.2s direct RPC must also stay asleep (no resurrected cache fallback).
			remoteDelay.Store(int64(2200 * time.Millisecond))
			if v := sp.s.superState(t.Context()); v.Router.Alive || v.Router.PaneID != "" {
				t.Fatalf("timeout fallback resurrected closed Router after %s: %+v", tc.method, v.Router)
			}
		})
	}
}

func TestSuperStateSameIDRecreatedAfterCloseAcceptedImmediately(t *testing.T) {
	t.Parallel()
	sp, _, _ := newPendingTestEnv(t)
	remoteHome := t.TempDir()
	sp.rsync.machine = "node-a"
	sp.rsync.dir = remoteHome
	sp.mu.Lock()
	sp.setRouterOn("node-a", "")
	sp.mu.Unlock()

	var mu sync.Mutex
	hasRouter := true
	sessionID := "sess-old"
	var remoteDelay atomic.Int64

	var connCount atomic.Int32
	conn1Opened := make(chan struct{}, 1)
	conn2Opened := make(chan struct{}, 1)
	conn2Frames := make(chan []byte, 4)

	watchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", 500)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(200)
		fl.Flush()
		idx := connCount.Add(1)
		if idx == 1 {
			select {
			case conn1Opened <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		if idx == 2 {
			select {
			case conn2Opened <- struct{}{}:
			default:
			}
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case frame := <-conn2Frames:
				_, _ = w.Write(frame)
				fl.Flush()
			}
		}
	}))
	t.Cleanup(watchSrv.Close)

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
			if req.Method == "workspace.close" {
				mu.Lock()
				hasRouter = false
				mu.Unlock()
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
			mu.Lock()
			alive, sess := hasRouter, sessionID
			mu.Unlock()
			agents := []map[string]any{}
			if alive {
				agents = append(agents, map[string]any{
					"pane_id": "w1:p1", "workspace_id": "w1", "cwd": remoteHome,
					"name": routerName, "agent": "claude", "agent_status": "working",
					"agent_session": map[string]any{"kind": "id", "value": sess},
				})
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"agents": agents}})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	})

	sp.s.herdr.mu.RLock()
	mc := sp.s.herdr.remote["node-a"]
	sp.s.herdr.mu.RUnlock()
	mc.client = &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, watchSrv.Listener.Addr().String())
			},
		},
	}

	watchCtx, cancelWatch := context.WithCancel(t.Context())
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		sp.s.herdr.watch(watchCtx, mc)
	}()
	t.Cleanup(func() {
		cancelWatch()
		<-watchDone
	})
	<-conn1Opened

	// 1. Confirm initial w1:p1@node-a, then close workspace w1@node-a.
	if v := sp.s.superState(t.Context()); !v.Router.Alive {
		t.Fatalf("initial Router = %+v, want alive", v.Router)
	}
	if err := sp.s.herdr.Call(t.Context(), "workspace.close", map[string]any{"workspace_id": "w1@node-a"}, nil); err != nil {
		t.Fatalf("workspace.close failed: %v", err)
	}
	select {
	case <-conn2Opened:
	case <-time.After(2 * time.Second):
		t.Fatal("post-close watch stream did not open")
	}
	if v := sp.s.superState(t.Context()); v.Router.Alive {
		t.Fatalf("after close expected asleep, got %+v", v.Router)
	}

	// 2. Immediately recreate Router reusing the EXACT same IDs (w1 / w1:p1) with a new session
	// and deliver it on post-close watch conn2: must be accepted immediately, never blacklisted!
	mu.Lock()
	hasRouter = true
	sessionID = "sess-new"
	mu.Unlock()
	newFrame, _ := json.Marshal(map[string]any{
		"agent.list": map[string]any{
			"agents": []map[string]any{{
				"pane_id": "w1:p1", "workspace_id": "w1", "cwd": remoteHome,
				"name": routerName, "agent": "claude", "agent_status": "working",
				"agent_session": map[string]any{"kind": "id", "value": "sess-new"},
			}},
		},
	})
	conn2Frames <- append(newFrame, '\n')
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := mc.snap.get("agent.list"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recreated same-ID Router frame on post-close watch stream was rejected")
		}
		time.Sleep(15 * time.Millisecond)
	}
	if v := sp.s.superState(t.Context()); !v.Router.Alive || v.Router.Status != "working" || v.Router.PaneID != "w1:p1@node-a" {
		t.Fatalf("recreated same-ID Router = %+v, want alive working w1:p1@node-a", v.Router)
	}

	// 3. Even if watch snapshot subsequently expires and direct RPC times out at 2.2s, warm cache preserves it.
	mc.snap.clear()
	remoteDelay.Store(int64(2200 * time.Millisecond))
	if v := sp.s.superState(t.Context()); !v.Router.Alive || v.Router.Status != "working" || v.Router.PaneID != "w1:p1@node-a" {
		t.Fatalf("recreated same-ID Router warm fallback = %+v, want alive working w1:p1@node-a", v.Router)
	}
}

func TestSuperStateClosingUnrelatedLocalPanePreservesRemoteRouter(t *testing.T) {
	t.Parallel()
	sp, _, _ := newPendingTestEnv(t)
	remoteHome := t.TempDir()
	sp.rsync.machine = "node-a"
	sp.rsync.dir = remoteHome
	sp.mu.Lock()
	sp.setRouterOn("node-a", "")
	sp.mu.Unlock()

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
			result := map[string]any{}
			if req.Method == "agent.list" {
				result["agents"] = []any{}
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": result})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	}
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
			if req.Method == "agent.list" {
				t.Errorf("expected fresh remote watch snapshot for agent.list, got live RPC")
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{}})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	})

	// Populate a fresh remote watch snapshot containing running Router w1:p1@node-a.
	remoteSnap, _ := json.Marshal(map[string]any{
		"agents": []map[string]any{{
			"pane_id": "w1:p1@node-a", "workspace_id": "w1@node-a", "cwd": remoteHome,
			"name": routerName, "agent": "claude", "agent_status": "working",
		}},
	})
	sp.s.herdr.mu.RLock()
	mc := sp.s.herdr.remote["node-a"]
	sp.s.herdr.mu.RUnlock()
	mc.snap.set(map[string]json.RawMessage{"agent.list": remoteSnap})

	// Close an unrelated pane with the SAME raw ID (w1:p1) on Hub local machine ("").
	if err := sp.s.herdr.Call(t.Context(), "pane.close", map[string]any{"pane_id": "w1:p1"}, nil); err != nil {
		t.Fatalf("local pane.close failed: %v", err)
	}

	// Remote Router must remain alive/working from its unaffected watch snapshot across repeated reads.
	for i := range 2 {
		v := sp.s.superState(t.Context())
		if !v.Router.Alive || v.Router.Status != "working" || v.Router.PaneID != "w1:p1@node-a" {
			t.Fatalf("read %d after unrelated local pane.close misreported remote Router: %+v", i, v.Router)
		}
	}
}
