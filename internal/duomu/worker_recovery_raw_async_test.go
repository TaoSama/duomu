package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func interceptHerdrDialWithCtx(base func(context.Context) (net.Conn, error), hook func(ctx context.Context, method string, params map[string]any) error) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		client, proxy := net.Pipe()
		go func() {
			defer proxy.Close()
			br := bufio.NewReader(proxy)
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(line, &req) == nil && hook != nil {
				if err := hook(ctx, req.Method, req.Params); err != nil {
					return
				}
			}
			backend, err := base(ctx)
			if err != nil {
				return
			}
			defer backend.Close()
			if _, err := backend.Write(line); err != nil {
				return
			}
			_, _ = io.Copy(proxy, backend)
		}()
		return client, nil
	}
}

func TestRecoverStartingIgnoresRememberedNameOnUnnamedReplacement(t *testing.T) {
	cases := []struct {
		name       string
		earlyBound bool
		preSwap    bool
	}{
		{name: "name match with remembered cache rejects unnamed replacement before pane.get"},
		{name: "early-bound pane with remembered cache rejects unnamed replacement before pane.get", earlyBound: true},
		{name: "early-bound pane with remembered cache rejects already-unnamed replacement before agent.list", earlyBound: true, preSwap: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			f.ws["r"] = routerName
			f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}

			proj := filepath.Join(sp.s.home, "proj-remembered")
			f.ws["ws-other"] = "manual-space"
			initialName := "live-by-name"
			if tc.preSwap {
				initialName = ""
			}
			f.panes["ws-other:p1"] = &fakePane{
				ws:     "ws-other",
				name:   initialName,
				kind:   "claude",
				cwd:    proj,
				status: "idle",
				screen: workerIdleScreen("claude"),
				sim:    true,
			}
			// Register a real remembered name cache entry before recovery runs.
			sp.s.herdr.Remember("ws-other:p1", "live-by-name")

			var swapped atomic.Bool
			if !tc.preSwap {
				baseDial := sp.s.herdr.local.conn.dial
				sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, _ map[string]any) error {
					if method == "pane.get" && swapped.CompareAndSwap(false, true) {
						f.mu.Lock()
						f.panes["ws-other:p1"] = &fakePane{
							ws:     "ws-other",
							kind:   "claude",
							cwd:    proj,
							status: "idle",
							screen: workerIdleScreen("claude"),
							sim:    true,
						}
						f.mu.Unlock()
					}
					return nil
				})
			}

			w := &Worker{
				Name:      "live-by-name",
				Kind:      "claude",
				Thread:    mainThread,
				Cwd:       proj,
				Status:    "starting",
				CreatedAt: time.Now().Add(-time.Minute),
			}
			if tc.earlyBound {
				w.PaneID = "ws-other:p1"
				w.WorkspaceID = "ws-other"
			}
			sp.st.Workers[w.Name] = w
			tr := sp.Ingest("system", mainThread, routerName, "synthetic task for remembered name", "", w.Name, w.Name)
			tr.Receipt = &deliveryReceipt{Target: w.Name, State: "launching"}
			sp.startingRecoveryPending = true

			sp.tick(t.Context())
			sp.waitStartingRecovery(t.Context())
			sp.tick(t.Context())

			if !tc.preSwap && !swapped.Load() {
				t.Fatal("expected pane swap before pane.get to trigger")
			}
			if f.count("agent.rename") != 0 || f.count("pane.close") != 0 {
				t.Fatalf("unnamed replacement pane was mutated: rename=%d close=%d", f.count("agent.rename"), f.count("pane.close"))
			}
			f.mu.Lock()
			gotName := f.panes["ws-other:p1"].name
			said := append([]string{}, f.panes["ws-other:p1"].said...)
			f.mu.Unlock()
			if gotName != "" || len(said) != 0 {
				t.Fatalf("unnamed replacement session received task or name: rawName=%q said=%q", gotName, said)
			}
			sp.mu.Lock()
			status, ended, boundPane, boundWS, receiptState := w.Status, w.Ended, w.PaneID, w.WorkspaceID, tr.Receipt.State
			sp.mu.Unlock()
			if !ended || status != "failed" || boundPane != "" || boundWS != "" || receiptState != "failed" {
				t.Fatalf("worker did not reject remembered-name replacement: status=%q ended=%v pane=%q ws=%q receipt=%q",
					status, ended, boundPane, boundWS, receiptState)
			}
			if cached := sp.s.herdr.namedFor("ws-other:p1"); cached != "" {
				t.Fatalf("stale remembered name was not cleared: got %q", cached)
			}
		})
	}

	t.Run("early-bound unnamed pane with remembered cache recovers when session matches", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		f.ws["r"] = routerName
		f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}

		proj := filepath.Join(sp.s.home, "proj-remembered-sess")
		logPath := filepath.Join(t.TempDir(), "11111111-2222-3333-4444-555555555555.jsonl")
		if err := os.WriteFile(logPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		f.ws["ws-sess"] = "live-by-sess"
		f.panes["ws-sess:p1"] = &fakePane{
			ws:     "ws-sess",
			kind:   "claude",
			cwd:    proj,
			log:    logPath,
			status: "idle",
			screen: workerIdleScreen("claude"),
			sim:    true,
		}
		sp.s.herdr.Remember("ws-sess:p1", "live-by-sess")

		w := &Worker{
			Name:        "live-by-sess",
			Kind:        "claude",
			Thread:      mainThread,
			Cwd:         proj,
			Session:     "11111111-2222-3333-4444-555555555555",
			PaneID:      "ws-sess:p1",
			WorkspaceID: "ws-sess",
			Status:      "starting",
			CreatedAt:   time.Now().Add(-time.Minute),
		}
		sp.st.Workers[w.Name] = w
		tr := sp.Ingest("system", mainThread, routerName, "synthetic task for verified session", "", w.Name, w.Name)
		tr.Receipt = &deliveryReceipt{Target: w.Name, State: "launching"}
		sp.startingRecoveryPending = true

		sp.tick(t.Context())
		sp.waitStartingRecovery(t.Context())
		sp.tick(t.Context())

		sp.mu.Lock()
		status, ended, boundPane, receiptState := w.Status, w.Ended, w.PaneID, tr.Receipt.State
		sp.mu.Unlock()
		if ended || (status != "idle" && status != "working") || boundPane != "ws-sess:p1" || receiptState != "in_session" {
			t.Fatalf("verified session orphan did not recover: status=%q ended=%v pane=%q receipt=%q",
				status, ended, boundPane, receiptState)
		}
		f.mu.Lock()
		said := append([]string{}, f.panes["ws-sess:p1"].said...)
		f.mu.Unlock()
		if len(said) != 1 || !strings.Contains(said[0], "synthetic task for verified session") {
			t.Fatalf("verified session pane did not receive task once: %q", said)
		}
	})
}

func TestHeldRemoteRecoveryDoesNotBlockLocalSubscriberAndBoundsRetries(t *testing.T) {
	remote := newFakeHerdr(t)
	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)

	var holdWS atomic.Bool
	holdWS.Store(true)
	var wsCalls atomic.Int32
	wsEntered := make(chan struct{})
	wsEnteredOnce := sync.OnceFunc(func() { close(wsEntered) })
	releaseWS := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(releaseWS) })
	t.Cleanup(releaseOnce)

	m.conn.dial = interceptHerdrDialWithCtx(remote.dial, func(ctx context.Context, method string, _ map[string]any) error {
		if method == "workspace.list" {
			wsCalls.Add(1)
			if holdWS.Load() {
				wsEnteredOnce()
				select {
				case <-releaseWS:
					return context.Canceled
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		return nil
	})

	local := newFakeHerdr(t)
	h.local.conn.dial = local.dial
	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.sup = sp

	var nowNano atomic.Int64
	nowNano.Store(time.Now().UnixNano())
	sp.nowFn = func() time.Time { return time.Unix(0, nowNano.Load()) }

	local.ws["r"] = routerName
	local.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}
	local.ws["wL"] = "healthy-local"
	local.panes["wL:p1"] = &fakePane{
		ws:     "wL",
		name:   "healthy-local",
		kind:   "claude",
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}

	const thread = "timer:shared-held"
	sp.st.Threads[thread] = &Thread{ID: thread, Subscribers: []string{"healthy-local", "pending-remote"}}
	sp.st.Workers["healthy-local"] = &Worker{
		Name:        "healthy-local",
		Kind:        "claude",
		Thread:      thread,
		Status:      "idle",
		PaneID:      "wL:p1",
		WorkspaceID: "wL",
		CreatedAt:   time.Now().Add(-10 * time.Minute),
	}
	sp.st.Workers["pending-remote"] = &Worker{
		Name:        "pending-remote",
		Kind:        "claude",
		Machine:     m.ID,
		Thread:      thread,
		Status:      "starting",
		PaneID:      join("wR:p1", m.ID),
		WorkspaceID: join("wR", m.ID),
		CreatedAt:   time.Now().Add(-10 * time.Minute),
	}
	sp.startingRecoveryPending = true

	tr := sp.Ingest("timer", thread, "tm1", "shared event while remote holds workspace.list", "", "", "tm1")

	for i := range 3 {
		start := time.Now()
		sp.tick(t.Context())
		if dur := time.Since(start); dur > 1500*time.Millisecond {
			t.Fatalf("tick %d blocked for %v while remote held workspace.list", i+1, dur)
		}
		if i == 0 {
			select {
			case <-wsEntered:
			case <-time.After(2 * time.Second):
				t.Fatal("background recovery did not reach remote workspace.list")
			}
		}
	}

	local.mu.Lock()
	healthySaid := append([]string{}, local.panes["wL:p1"].said...)
	local.mu.Unlock()
	if len(healthySaid) != 1 || !strings.Contains(healthySaid[0], tr.Text) {
		t.Fatalf("local subscriber did not receive event promptly once: %q", healthySaid)
	}
	if got := wsCalls.Load(); got != 1 {
		t.Fatalf("concurrent recovery probes were not bounded to 1: workspace.list calls=%d", got)
	}
	sp.mu.Lock()
	targets := slices.Clone(tr.Targets)
	remoteStatus := sp.st.Workers["pending-remote"].Status
	pending := sp.startingRecoveryPending
	_, remoteDelivered := tr.Deliveries["pending-remote"]
	sp.mu.Unlock()
	if !slices.Equal(targets, []string{"pending-remote"}) || remoteStatus != "starting" || !pending || remoteDelivered {
		t.Fatalf("unexpected pending state while remote held: targets=%v status=%q pending=%v delivered=%v",
			targets, remoteStatus, pending, remoteDelivered)
	}

	// Unblock the held probe so the first background pass finishes with failure
	// and enters retry backoff, then confirm an immediate tick respects backoff.
	releaseOnce()
	sp.waitStartingRecovery(t.Context())
	sp.tick(t.Context())
	if got := wsCalls.Load(); got != 1 {
		t.Fatalf("tick ignored recovery retry backoff: workspace.list calls=%d, want 1", got)
	}

	// Restore remote workspace.list, advance past backoff, and confirm recovery
	// delivers the deferred event to pending-remote without duplicating local.
	remote.mu.Lock()
	remote.ws["wR"] = "pending-remote"
	remote.panes["wR:p1"] = &fakePane{
		ws:     "wR",
		kind:   "claude",
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}
	remote.mu.Unlock()
	holdWS.Store(false)
	nowNano.Add(int64(startingRecoveryRetryBase + time.Second))

	sp.tick(t.Context())
	sp.waitStartingRecovery(t.Context())
	sp.tick(t.Context())

	if got := wsCalls.Load(); got != 2 {
		t.Fatalf("expected exactly one retry probe after backoff: workspace.list calls=%d", got)
	}
	remote.mu.Lock()
	remoteSaid := append([]string{}, remote.panes["wR:p1"].said...)
	remote.mu.Unlock()
	local.mu.Lock()
	healthySaidAfter := append([]string{}, local.panes["wL:p1"].said...)
	local.mu.Unlock()
	if len(remoteSaid) != 1 || !strings.Contains(remoteSaid[0], tr.Text) {
		t.Fatalf("recovered remote subscriber did not receive deferred event: %q", remoteSaid)
	}
	if len(healthySaidAfter) != 1 {
		t.Fatalf("local subscriber received duplicate after remote recovered: %q", healthySaidAfter)
	}
	if sp.hasStartingRecoveryPending() {
		t.Fatal("startingRecoveryPending did not clear after remote recovered")
	}
}

func TestConcurrentRecoveryDuringTickDoesNotRerouteToRouter(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.ws["r"] = routerName
	f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}

	proj := filepath.Join(sp.s.home, "proj-concurrent")
	f.ws["w1"] = "race-recover"
	f.panes["w1:p1"] = &fakePane{
		ws:     "w1",
		kind:   "claude",
		cwd:    proj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}

	w := &Worker{
		Name:        "race-recover",
		Kind:        "claude",
		Thread:      mainThread,
		Cwd:         proj,
		Status:      "starting",
		PaneID:      "w1:p1",
		WorkspaceID: "w1",
		CreatedAt:   time.Now().Add(-10 * time.Minute),
	}
	sp.st.Workers[w.Name] = w
	tr := sp.Ingest("system", mainThread, routerName, "synthetic brief during concurrent recovery", "", w.Name, w.Name)
	tr.Receipt = &deliveryReceipt{Target: w.Name, State: "launching"}
	sp.startingRecoveryPending = true

	// Delay agent.list slightly while recovery completes concurrently so tick's
	// first list predates agent.rename while recovery finishes before delivery.
	var delayed atomic.Bool
	baseDial := sp.s.herdr.local.conn.dial
	sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, _ map[string]any) error {
		if method == "agent.list" && delayed.CompareAndSwap(false, true) {
			time.Sleep(40 * time.Millisecond)
		}
		return nil
	})

	sp.tick(t.Context())
	sp.waitStartingRecovery(t.Context())
	sp.tick(t.Context())

	sp.mu.Lock()
	status, receiptState := w.Status, tr.Receipt.State
	targets := slices.Clone(tr.Targets)
	sp.mu.Unlock()
	if (status != "idle" && status != "working") || receiptState != "in_session" {
		t.Fatalf("concurrently recovered worker was rerouted or failed: status=%q receipt=%q targets=%v",
			status, receiptState, targets)
	}
	f.mu.Lock()
	said := append([]string{}, f.panes["w1:p1"].said...)
	routerSaid := append([]string{}, f.panes["r:p1"].said...)
	f.mu.Unlock()
	if len(said) != 1 || !strings.Contains(said[0], tr.Text) {
		t.Fatalf("recovered worker did not receive brief: %q", said)
	}
	if len(routerSaid) != 0 {
		t.Fatalf("brief was wrongly rerouted to Router: %q", routerSaid)
	}
}
