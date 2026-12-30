package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRecoverStartingPreListUnnamedClearsCacheAndBlocksBroadcast(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.ws["r"] = routerName
	f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}

	proj := filepath.Join(sp.s.home, "proj-prelist")
	f.ws["manual"] = "manual-space"
	f.panes["manual:p1"] = &fakePane{
		ws:     "manual",
		name:   "",
		kind:   "claude",
		cwd:    proj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}
	f.ws["wH"] = "healthy"
	f.panes["wH:p1"] = &fakePane{
		ws:     "wH",
		name:   "healthy",
		kind:   "claude",
		cwd:    proj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}

	// Old remembered name points to the pane that already turned unnamed before agent.list.
	sp.s.herdr.Remember("manual:p1", "victim")

	sp.st.Workers["healthy"] = &Worker{
		Name:        "healthy",
		Kind:        "claude",
		Thread:      "timer:shared-prelist",
		Cwd:         proj,
		Status:      "idle",
		PaneID:      "wH:p1",
		WorkspaceID: "wH",
		CreatedAt:   time.Now().Add(-10 * time.Minute),
	}
	victim := &Worker{
		Name:      "victim",
		Kind:      "claude",
		Thread:    mainThread,
		Cwd:       proj,
		Status:    "starting",
		CreatedAt: time.Now().Add(-3 * time.Minute),
	}
	sp.st.Workers[victim.Name] = victim
	sp.st.Threads["timer:shared-prelist"] = &Thread{
		ID:          "timer:shared-prelist",
		Subscribers: []string{"healthy", "victim"},
	}

	direct := sp.Ingest("system", mainThread, routerName, "synthetic direct task", "", "victim", "victim")
	direct.Receipt = &deliveryReceipt{Target: "victim", State: "launching"}
	broadcast := sp.Ingest("timer", "timer:shared-prelist", "tm1", "synthetic broadcast task", "", "", "tm1")
	broadcast.Targets = []string{"healthy", "victim"}
	sp.startingRecoveryPending = true

	sp.tick(t.Context())
	sp.waitStartingRecovery(t.Context())
	sp.tick(t.Context())
	sp.tick(t.Context())

	// Even a direct delivery call with a stale batch must be refused for an ended failed worker.
	sp.deliver(t.Context(), "victim", []*Trigger{broadcast})

	if f.count("agent.rename") != 0 || f.count("pane.close") != 0 {
		t.Fatalf("manual unnamed pane was mutated: rename=%d close=%d", f.count("agent.rename"), f.count("pane.close"))
	}
	f.mu.Lock()
	manualSaid := append([]string{}, f.panes["manual:p1"].said...)
	healthySaid := append([]string{}, f.panes["wH:p1"].said...)
	f.mu.Unlock()
	if len(manualSaid) != 0 {
		t.Fatalf("unnamed manual pane received broadcast after pre-list unnamed failure: %q", manualSaid)
	}
	if len(healthySaid) != 1 || !strings.Contains(healthySaid[0], broadcast.Text) {
		t.Fatalf("healthy subscriber did not receive broadcast once: %q", healthySaid)
	}
	sp.mu.Lock()
	status, ended, boundPane, directState := victim.Status, victim.Ended, victim.PaneID, direct.Receipt.State
	sp.mu.Unlock()
	if !ended || status != "failed" || boundPane != "" || directState != "failed" {
		t.Fatalf("victim state = status=%q ended=%v pane=%q receipt=%q", status, ended, boundPane, directState)
	}
	if cache := sp.s.herdr.namedFor("manual:p1"); cache != "" {
		t.Fatalf("remembered name cache survived failed recovery: %q", cache)
	}
	if routed := sp.s.herdr.listedPaneOfName("victim"); routed != "" {
		t.Fatalf("route index still points to manual pane: %q", routed)
	}
}

func TestRecoverStartingRejectWithLateStaleAgentListDoesNotRouteOrDeliver(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.ws["r"] = routerName
	f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}

	proj := filepath.Join(sp.s.home, "proj-late-list")
	f.ws["manual"] = "manual-space"
	f.panes["manual:p1"] = &fakePane{
		ws:     "manual",
		name:   "victim",
		kind:   "claude",
		cwd:    proj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}
	f.ws["wH"] = "healthy"
	f.panes["wH:p1"] = &fakePane{
		ws:     "wH",
		name:   "healthy",
		kind:   "claude",
		cwd:    proj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}
	sp.s.herdr.Remember("manual:p1", "victim")

	sp.st.Workers["healthy"] = &Worker{
		Name:        "healthy",
		Kind:        "claude",
		Thread:      "timer:shared-late",
		Cwd:         proj,
		Status:      "idle",
		PaneID:      "wH:p1",
		WorkspaceID: "wH",
		CreatedAt:   time.Now().Add(-10 * time.Minute),
	}
	victim := &Worker{
		Name:      "victim",
		Kind:      "claude",
		Thread:    mainThread,
		Cwd:       proj,
		Status:    "starting",
		CreatedAt: time.Now().Add(-time.Minute),
	}
	sp.st.Workers[victim.Name] = victim
	sp.st.Threads["timer:shared-late"] = &Thread{
		ID:          "timer:shared-late",
		Subscribers: []string{"healthy", "victim"},
	}

	direct := sp.Ingest("system", mainThread, routerName, "synthetic direct task", "", "victim", "victim")
	direct.Receipt = &deliveryReceipt{Target: "victim", State: "launching"}
	broadcast := sp.Ingest("timer", "timer:shared-late", "tm1", "synthetic late-list broadcast", "", "", "tm1")
	broadcast.Targets = []string{"healthy", "victim"}
	sp.startingRecoveryPending = true

	// Defer automatic recovery in tick #1 briefly so tick #1's normal agent.list
	// samples the pre-swap raw name first and pauses its reply on the wire.
	sp.mu.Lock()
	sp.startingRecovery.retryAt = time.Now().Add(time.Minute)
	sp.startingRecovery.retryEpoch = machineEpoch.Load()
	sp.mu.Unlock()

	tickListSampled := make(chan struct{})
	tickListRelease := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(tickListRelease) })
	t.Cleanup(releaseOnce)

	var agentListCalls atomic.Int32
	var swapped atomic.Bool
	baseDial := sp.s.herdr.local.conn.dial
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		client, proxy := net.Pipe()
		go func() {
			defer proxy.Close()
			br := bufio.NewReader(proxy)
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				Method string `json:"method"`
			}
			_ = json.Unmarshal(line, &req)
			if req.Method == "pane.get" && swapped.CompareAndSwap(false, true) {
				f.mu.Lock()
				f.panes["manual:p1"] = &fakePane{
					ws:     "manual",
					name:   "",
					kind:   "claude",
					cwd:    proj,
					status: "idle",
					screen: workerIdleScreen("claude"),
					sim:    true,
				}
				f.mu.Unlock()
			}
			backend, err := baseDial(ctx)
			if err != nil {
				return
			}
			defer backend.Close()
			if _, err := backend.Write(line); err != nil {
				return
			}
			reply, err := io.ReadAll(backend)
			if err != nil {
				return
			}
			if req.Method == "agent.list" && agentListCalls.Add(1) == 1 {
				close(tickListSampled)
				select {
				case <-tickListRelease:
				case <-ctx.Done():
					return
				}
			}
			_, _ = proxy.Write(reply)
		}()
		return client, nil
	}

	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		sp.tick(t.Context())
	}()

	select {
	case <-tickListSampled:
	case <-time.After(5 * time.Second):
		t.Fatal("tick agent.list did not sample pre-swap response")
	}

	// Run recovery while tick's pre-swap agent.list reply is still held in flight.
	sp.mu.Lock()
	sp.startingRecovery.retryAt = time.Time{}
	sp.mu.Unlock()
	sp.startStartingRecovery(t.Context())
	sp.waitStartingRecovery(t.Context())

	if !swapped.Load() {
		t.Fatal("expected pane swap before pane.get")
	}

	// Release the stale pre-swap agent.list response back into the running tick.
	releaseOnce()
	select {
	case <-tickDone:
	case <-time.After(5 * time.Second):
		t.Fatal("tick did not finish after releasing stale agent.list response")
	}
	sp.tick(t.Context())

	if f.count("agent.rename") != 0 || f.count("pane.close") != 0 {
		t.Fatalf("swapped manual pane was mutated: rename=%d close=%d", f.count("agent.rename"), f.count("pane.close"))
	}
	f.mu.Lock()
	manualSaid := append([]string{}, f.panes["manual:p1"].said...)
	healthySaid := append([]string{}, f.panes["wH:p1"].said...)
	f.mu.Unlock()
	if len(manualSaid) != 0 {
		t.Fatalf("late stale agent.list delivered broadcast to manual pane: %q", manualSaid)
	}
	if len(healthySaid) != 1 || !strings.Contains(healthySaid[0], broadcast.Text) {
		t.Fatalf("healthy subscriber did not receive broadcast once: %q", healthySaid)
	}
	sp.mu.Lock()
	status, ended, boundPane, directState := victim.Status, victim.Ended, victim.PaneID, direct.Receipt.State
	sp.mu.Unlock()
	if !ended || status != "failed" || boundPane != "" || directState != "failed" {
		t.Fatalf("victim state = status=%q ended=%v pane=%q receipt=%q", status, ended, boundPane, directState)
	}
	if cache := sp.s.herdr.namedFor("manual:p1"); cache != "" {
		t.Fatalf("remembered name cache not cleared: %q", cache)
	}
	if routed := sp.s.herdr.listedPaneOfName("victim"); routed != "" {
		t.Fatalf("stale agent.list rebuilt route index for rejected worker: %q", routed)
	}
}

func TestNodeAttachDuringInFlightRecoveryClearsBackoffAndWakesRetry(t *testing.T) {
	for _, wiredOnChange := range []bool{true, false} {
		name := "without setSuper onChange"
		if wiredOnChange {
			name = "with setSuper onChange"
		}
		t.Run(name, func(t *testing.T) {
			oldRemote := newFakeHerdr(t)
			h, oldNode := remoteNode(t, oldRemote, http.NotFoundHandler(), true)

			oldWSEntered := make(chan struct{})
			oldWSEnteredOnce := sync.OnceFunc(func() { close(oldWSEntered) })
			releaseOldWS := make(chan struct{})
			releaseOldOnce := sync.OnceFunc(func() { close(releaseOldWS) })
			t.Cleanup(releaseOldOnce)

			oldNode.conn.dial = interceptHerdrDialWithCtx(oldRemote.dial, func(ctx context.Context, method string, _ map[string]any) error {
				if method == "workspace.list" {
					oldWSEnteredOnce()
					select {
					case <-releaseOldWS:
						return errors.New("old connection failed after node reattach")
					case <-ctx.Done():
						return ctx.Err()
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
			if wiredOnChange {
				s.setSuper(sp)
			} else {
				s.sup = sp
			}
			sp.st.Settings.Paused = true

			w := &Worker{
				Name:        "reattach-remote",
				Kind:        "claude",
				Machine:     oldNode.ID,
				Thread:      mainThread,
				Status:      "starting",
				PaneID:      join("wR:p1", oldNode.ID),
				WorkspaceID: join("wR", oldNode.ID),
				CreatedAt:   time.Now().Add(-time.Minute),
			}
			sp.st.Workers[w.Name] = w
			sp.startingRecoveryPending = true

			// Start old recovery probe on the initial node connection.
			sp.tick(t.Context())
			select {
			case <-oldWSEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("initial recovery probe did not enter old node workspace.list")
			}

			// While old probe is still in flight, attach a healthy replacement node with the same ID.
			newRemote := newFakeHerdr(t)
			newRemote.ws["wR"] = "reattach-remote"
			newRemote.panes["wR:p1"] = &fakePane{
				ws:     "wR",
				kind:   "claude",
				status: "idle",
				screen: workerIdleScreen("claude"),
				sim:    true,
			}
			var postAttachWSProbes atomic.Int32
			newNode := &Machine{
				ID:     oldNode.ID,
				Name:   oldNode.Name,
				Online: true,
				conn: &herdrConn{
					dial: interceptHerdrDial(newRemote.dial, func(method string, _ map[string]any) error {
						if method == "workspace.list" {
							postAttachWSProbes.Add(1)
						}
						return nil
					}),
				},
			}
			h.attach(newNode)

			// An intermediate tick while the old probe is still running keeps concurrency bounded at 1.
			sp.tick(t.Context())
			// Drain any wake queued by attach so we verify old probe exit itself re-wakes scheduling.
			select {
			case <-sp.routerWakeCh:
			default:
			}

			// Fail the old probe and wait for it to exit.
			releaseOldOnce()
			sp.waitStartingRecovery(t.Context())

			sp.mu.Lock()
			retryAt, failures := sp.startingRecovery.retryAt, sp.startingRecovery.failures
			sp.mu.Unlock()
			if !retryAt.IsZero() || failures != 0 {
				t.Fatalf("stale probe after node attach wrote backoff: retryAt=%v failures=%d", retryAt, failures)
			}
			select {
			case <-sp.routerWakeCh:
			case <-time.After(time.Second):
				t.Fatal("stale probe exit after node attach did not re-wake scheduler")
			}

			// Next tick immediately probes the newly attached node without waiting for backoff.
			sp.tick(t.Context())
			sp.waitStartingRecovery(t.Context())

			if got := postAttachWSProbes.Load(); got != 1 {
				t.Fatalf("post-attach workspace.list probes = %d, want 1", got)
			}
			sp.mu.Lock()
			status, ended, pending := w.Status, w.Ended, sp.startingRecoveryPending
			sp.mu.Unlock()
			if ended || status != "idle" || pending {
				t.Fatalf("worker did not recover immediately on reattached node: status=%q ended=%v pending=%v",
					status, ended, pending)
			}
		})
	}
}
