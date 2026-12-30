package duomu

import (
	"bufio"
	"context"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestSuperChatSnapshotDoesNotWaitForUnrelatedMachine(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	addOnlineRemoteMachine(sp.s.herdr, "slow", t.TempDir(), func(ctx context.Context) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	sp.mu.Lock()
	sp.addEntryLocked("user", mainThread, "chat remains available", "", "")
	sp.mu.Unlock()

	got := make(chan superView, 1)
	go func() { got <- sp.s.superStateWindow(ctx, true, false) }()
	select {
	case v := <-got:
		if len(v.Entries) == 0 || v.Entries[len(v.Entries)-1].Text != "chat remains available" {
			t.Fatalf("main chat snapshot omitted the latest entry: %+v", v.Entries)
		}
	case <-time.After(750 * time.Millisecond):
		t.Fatal("cold main chat snapshot waited for an unrelated machine")
	}
}

func TestSuperSSEAndRouterDispatchWhileRemoteListingStalls(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.tickAgentPolls.wait = 0 // as in the hub: a slow list is left to a later tick
	pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	router := f.panes[pane]
	router.sim = true
	slow := make(chan struct{}, 1)
	addOnlineRemoteMachine(sp.s.herdr, "slow", t.TempDir(), func(ctx context.Context) (net.Conn, error) {
		select {
		case slow <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})

	server := httptest.NewServer(http.HandlerFunc(sp.s.streamState))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"?workers=summary", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	frames := make(chan string)
	go func() {
		defer close(frames)
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			select {
			case frames <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	waitFrame := func(want string) {
		t.Helper()
		deadline := time.NewTimer(900 * time.Millisecond)
		defer deadline.Stop()
		for {
			select {
			case line, ok := <-frames:
				if !ok {
					t.Fatalf("SSE ended before %q", want)
				}
				if strings.Contains(line, want) {
					return
				}
			case <-deadline.C:
				t.Fatalf("SSE delayed %q while a peer was slow", want)
			}
		}
	}
	waitFrame("event: super")
	select {
	case <-slow:
	case <-time.After(time.Second):
		t.Fatal("state sampler did not query the slow peer")
	}

	msg := "new task during a slow remote query"
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/super/say", strings.NewReader(`{"text":"`+msg+`"}`)).WithContext(ctx)
	sp.s.superSay(rec, r)
	if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("say = %d %s", rec.Code, rec.Body.String())
	}
	waitFrame(msg)
	stalled := func() *tickAgentPoll {
		sp.tickAgentPolls.mu.Lock()
		defer sp.tickAgentPolls.mu.Unlock()
		return sp.tickAgentPolls.poll["slow"]
	}
	sp.tick(ctx)
	first := stalled()
	if first == nil {
		t.Fatal("the tick waited for the slow machine to give up")
	}
	// On a busy computer even the healthy list may miss the first tick.
	waitFor(t, "the healthy Router to get its task", func() bool {
		if strings.Contains(strings.Join(snapshotSaid(f, router), "\n"), msg) {
			return true
		}
		sp.tick(ctx)
		return false
	})
	select {
	case <-first.done:
		t.Fatal("the healthy Router got its task only after the slow machine gave up")
	default:
	}
}

func TestSuperColdRouterRefreshCoalescesAndPublishesRecovery(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	remoteHome := t.TempDir()
	sp.rsync.machine, sp.rsync.dir = "target", remoteHome
	sp.mu.Lock()
	sp.setRouterOn("target", "")
	sp.mu.Unlock()

	remote := newFakeHerdr(t)
	pane := remote.add("router", routerLabel, routerName, "claude", remoteHome)
	gate := make(chan struct{})
	var calls atomic.Int32
	addOnlineRemoteMachine(sp.s.herdr, "target", remoteHome, func(ctx context.Context) (net.Conn, error) {
		calls.Add(1)
		select {
		case <-gate:
			return remote.dial(ctx)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	t.Cleanup(sp.stopRouterViewProbe)
	var readers sync.WaitGroup
	for range 12 {
		readers.Go(func() { _ = sp.s.superStateWindow(t.Context(), false, false) })
	}
	readers.Wait()
	waitFor(t, "one cold Router request", func() bool { return calls.Load() > 0 })
	if got := calls.Load(); got != 1 {
		t.Fatalf("cold target queried %d times for 12 concurrent views", got)
	}
	close(gate)
	waitFor(t, "recovered Router", func() bool {
		v := sp.s.superStateWindow(t.Context(), false, false)
		return v.Router.Alive && v.Router.PaneID == join(pane, "target")
	})
	if err := sp.s.herdr.Call(t.Context(), "workspace.close", map[string]any{"workspace_id": "router@target"}, nil); err != nil {
		t.Fatal(err)
	}
	if v := sp.s.superStateWindow(t.Context(), false, false); v.Router.Alive {
		t.Fatalf("closed Router survived a cached read: %+v", v.Router)
	}
}

// Other tests raise this wait. A hub that sets none has its answer after 150 ms.
func TestTickWaits150MillisecondsForASlowMachine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHerdr("", "test", t.TempDir())
		h.local.conn.dial = newFakeHerdr(t).dial
		addOnlineRemoteMachine(h, "slow", t.TempDir(), func(ctx context.Context) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		sp := &Super{s: &Server{herdr: h}}
		start := time.Now()
		_, answered, _, _ := sp.pollTickAgents(t.Context(), start, tickAgentFences{machines: map[string]tickAgentFence{}})
		if waited := time.Since(start); waited != 150*time.Millisecond {
			t.Errorf("the tick waited %v, want 150ms", waited)
		}
		if !maps.Equal(answered, map[string]bool{"": true}) {
			t.Errorf("answered: %v, want only this machine", answered)
		}
	})
}

func TestTickDeliversAfterSlowMachineReturnsItsList(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.tickAgentPolls.wait = 0 // as in the hub: a slow list is left to a later tick
	f := newFakeHerdr(t)
	dir := t.TempDir()
	pane := f.add("worker", "worker workspace", "worker", "claude", dir)
	worker := f.panes[pane]
	worker.sim = true
	gate := make(chan struct{})
	addOnlineRemoteMachine(sp.s.herdr, "target", t.TempDir(), func(ctx context.Context) (net.Conn, error) {
		select {
		case <-gate:
			return f.dial(ctx)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	sp.mu.Lock()
	sp.st.Workers["worker"] = &Worker{
		Name: "worker", Kind: "claude", Thread: mainThread, Status: "idle",
		Machine: "target", PaneID: join(pane, "target"), CreatedAt: time.Now(),
	}
	const msg = "task for the temporarily slow node"
	sp.ingestLocked("chat", mainThread, "you", msg, "", "worker", "")
	sp.mu.Unlock()

	sp.tick(t.Context())
	if got := snapshotSaid(f, worker); len(got) > 0 {
		t.Fatalf("dispatched before the target supplied its list: %q", got)
	}
	sp.tickAgentPolls.mu.Lock()
	pending := sp.tickAgentPolls.poll["target"]
	sp.tickAgentPolls.mu.Unlock()
	if pending == nil {
		t.Fatal("slow target probe did not remain in flight")
	}
	close(gate)
	select {
	case <-pending.done:
	case <-time.After(time.Second):
		t.Fatal("slow target did not finish after unblocking")
	}
	sp.tick(t.Context())
	if got := strings.Join(snapshotSaid(f, worker), "\n"); !strings.Contains(got, msg) {
		t.Fatalf("next tick did not deliver the pending task to the recovered node: %q", got)
	}
}

func TestTickDiscardsLateAgentListStartedBeforeWorkerSettled(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.tickAgentPolls.wait = 0 // as in the hub: a slow list is left to a later tick
	f := newFakeHerdr(t)
	dir := t.TempDir()
	pane := f.add("w1", "worker workspace", "", "", dir)
	sampled := make(chan struct{})
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	f.afterList = sync.OnceFunc(func() {
		close(sampled)
		<-gate
	})
	const machine, name = "target", "worker"
	addOnlineRemoteMachine(sp.s.herdr, machine, dir, f.dial)

	w := &Worker{
		Name: name, Kind: "claude", Thread: mainThread, Status: "starting",
		Machine: machine, PaneID: join(pane, machine),
		CreatedAt: time.Now().Add(-2 * workerStartGrace),
	}
	sp.mu.Lock()
	sp.st.Workers[name] = w
	sp.mu.Unlock()
	sp.tick(t.Context())
	select {
	case <-sampled:
	case <-time.After(time.Second):
		t.Fatal("slow node did not sample the list during startup")
	}
	sp.tickAgentPolls.mu.Lock()
	pending := sp.tickAgentPolls.poll[machine]
	sp.tickAgentPolls.mu.Unlock()
	if pending == nil {
		t.Fatal("startup list did not remain in flight")
	}

	// The workspace callback already bound the pane. Finishing startup only
	// changes the worker's eligibility to settle a missing-list entry.
	sp.mu.Lock()
	w.Status = "idle"
	sp.mu.Unlock()
	release()
	select {
	case <-pending.done:
	case <-time.After(time.Second):
		t.Fatal("startup list did not return after unblocking")
	}
	if !pending.answered {
		t.Fatal("precondition: startup list must have returned successfully")
	}
	f.mu.Lock()
	f.panes[pane].name, f.panes[pane].kind = name, w.Kind
	f.mu.Unlock()

	sp.tick(t.Context())
	sp.mu.Lock()
	misses := sp.workerMissed[name]
	sp.mu.Unlock()
	if misses != 0 {
		t.Fatalf("list sampled before startup finished counted %d misses against the settled worker", misses)
	}
}
