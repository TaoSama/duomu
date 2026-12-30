package duomu

import (
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRecoverStartingLiveReprobePreservesSelectionBasis(t *testing.T) {
	t.Run("name match rejects unnamed same-cwd same-kind replacement", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		f.ws["r"] = routerName
		f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}

		proj := filepath.Join(sp.s.home, "proj-name")
		f.ws["ws-other"] = "manual-space"
		f.panes["ws-other:p1"] = &fakePane{
			ws:     "ws-other",
			name:   "live-by-name",
			kind:   "claude",
			cwd:    proj,
			status: "idle",
			screen: workerIdleScreen("claude"),
			sim:    true,
		}

		var swapped atomic.Bool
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

		w := &Worker{
			Name:      "live-by-name",
			Kind:      "claude",
			Thread:    mainThread,
			Cwd:       proj,
			Status:    "starting",
			CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[w.Name] = w
		tr := sp.Ingest("system", mainThread, routerName, "synthetic task for name match", "", w.Name, w.Name)
		tr.Receipt = &deliveryReceipt{Target: w.Name, State: "launching"}
		sp.startingRecoveryPending = true

		sp.tick(t.Context())
		sp.waitStartingRecovery(t.Context())
		sp.tick(t.Context())

		if f.count("agent.rename") != 0 || f.count("pane.close") != 0 {
			t.Fatalf("replaced pane was renamed or closed: rename=%d close=%d", f.count("agent.rename"), f.count("pane.close"))
		}
		f.mu.Lock()
		said := append([]string{}, f.panes["ws-other:p1"].said...)
		gotName := f.panes["ws-other:p1"].name
		f.mu.Unlock()
		if len(said) != 0 || gotName != "" {
			t.Fatalf("unnamed replacement session was mutated or received task: name=%q said=%q", gotName, said)
		}
		sp.mu.Lock()
		status, ended, pane, receiptState := w.Status, w.Ended, w.PaneID, tr.Receipt.State
		sp.mu.Unlock()
		if !ended || status != "failed" || pane != "" || receiptState != "failed" {
			t.Fatalf("worker did not reject lost-name replacement: status=%q ended=%v pane=%q receipt=%q",
				status, ended, pane, receiptState)
		}
	})

	t.Run("label match rejects same-cwd same-kind replacement in another workspace", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		f.ws["r"] = routerName
		f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}

		proj := filepath.Join(sp.s.home, "proj-label")
		f.ws["one"] = "live-by-label"
		f.ws["other"] = "manual-other"
		f.panes["one:p1"] = &fakePane{
			ws:     "one",
			kind:   "claude",
			cwd:    proj,
			status: "idle",
			screen: workerIdleScreen("claude"),
			sim:    true,
		}

		var swapped atomic.Bool
		baseDial := sp.s.herdr.local.conn.dial
		sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, _ map[string]any) error {
			if method == "pane.get" && swapped.CompareAndSwap(false, true) {
				f.mu.Lock()
				f.panes["one:p1"] = &fakePane{
					ws:     "other",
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

		w := &Worker{
			Name:      "live-by-label",
			Kind:      "claude",
			Thread:    mainThread,
			Cwd:       proj,
			Status:    "starting",
			CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[w.Name] = w
		tr := sp.Ingest("system", mainThread, routerName, "synthetic task for label match", "", w.Name, w.Name)
		tr.Receipt = &deliveryReceipt{Target: w.Name, State: "launching"}
		sp.startingRecoveryPending = true

		sp.tick(t.Context())
		sp.waitStartingRecovery(t.Context())
		sp.tick(t.Context())

		if f.count("agent.rename") != 0 || f.count("pane.close") != 0 {
			t.Fatalf("moved-workspace pane was renamed or closed: rename=%d close=%d", f.count("agent.rename"), f.count("pane.close"))
		}
		f.mu.Lock()
		said := append([]string{}, f.panes["one:p1"].said...)
		gotName := f.panes["one:p1"].name
		f.mu.Unlock()
		if len(said) != 0 || gotName != "" {
			t.Fatalf("moved-workspace session was mutated or received task: name=%q said=%q", gotName, said)
		}
		sp.mu.Lock()
		status, ended, pane, receiptState := w.Status, w.Ended, w.PaneID, tr.Receipt.State
		sp.mu.Unlock()
		if !ended || status != "failed" || pane != "" || receiptState != "failed" {
			t.Fatalf("worker did not reject moved-workspace replacement: status=%q ended=%v pane=%q receipt=%q",
				status, ended, pane, receiptState)
		}
	})

	t.Run("session evidence rejects same-ws same-cwd replacement with different session", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		f.ws["r"] = routerName
		f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}

		proj := filepath.Join(sp.s.home, "proj-sess")
		f.ws["one"] = "live-by-sess"
		f.panes["one:p1"] = &fakePane{
			ws:     "one",
			kind:   "claude",
			cwd:    proj,
			log:    "sess-orig.jsonl",
			status: "idle",
			screen: workerIdleScreen("claude"),
			sim:    true,
		}

		var swapped atomic.Bool
		baseDial := sp.s.herdr.local.conn.dial
		sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, _ map[string]any) error {
			if method == "pane.get" && swapped.CompareAndSwap(false, true) {
				f.mu.Lock()
				f.panes["one:p1"] = &fakePane{
					ws:     "one",
					kind:   "claude",
					cwd:    proj,
					log:    "sess-other.jsonl",
					status: "idle",
					screen: workerIdleScreen("claude"),
					sim:    true,
				}
				f.mu.Unlock()
			}
			return nil
		})

		w := &Worker{
			Name:      "live-by-sess",
			Kind:      "claude",
			Thread:    mainThread,
			Cwd:       proj,
			Status:    "starting",
			CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[w.Name] = w
		tr := sp.Ingest("system", mainThread, routerName, "synthetic task for session match", "", w.Name, w.Name)
		tr.Receipt = &deliveryReceipt{Target: w.Name, State: "launching"}
		sp.startingRecoveryPending = true

		sp.tick(t.Context())
		sp.waitStartingRecovery(t.Context())
		sp.tick(t.Context())

		if f.count("agent.rename") != 0 || f.count("pane.close") != 0 {
			t.Fatalf("different-session pane was renamed or closed: rename=%d close=%d", f.count("agent.rename"), f.count("pane.close"))
		}
		f.mu.Lock()
		said := append([]string{}, f.panes["one:p1"].said...)
		f.mu.Unlock()
		if len(said) != 0 {
			t.Fatalf("different-session pane received task: %q", said)
		}
		sp.mu.Lock()
		status, ended, pane := w.Status, w.Ended, w.PaneID
		sp.mu.Unlock()
		if !ended || status != "failed" || pane != "" {
			t.Fatalf("worker did not reject session replacement: status=%q ended=%v pane=%q", status, ended, pane)
		}
	})
}

func TestPendingRemoteRecoveryDoesNotBlockHealthyThreadSubscriber(t *testing.T) {
	remote := newFakeHerdr(t)
	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)
	var failWS atomic.Bool
	failWS.Store(true)
	m.conn.dial = interceptHerdrDial(remote.dial, func(method string, _ map[string]any) error {
		if failWS.Load() && method == "workspace.list" {
			return errors.New("simulated remote workspace.list disconnect")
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

	const thread = "timer:shared-sub"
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

	tr := sp.Ingest("timer", thread, "tm1", "shared thread event", "", "", "tm1")
	for range 3 {
		sp.tick(t.Context())
	}
	sp.waitStartingRecovery(t.Context())

	local.mu.Lock()
	healthySaid := append([]string{}, local.panes["wL:p1"].said...)
	local.mu.Unlock()
	if len(healthySaid) != 1 || !strings.Contains(healthySaid[0], "shared thread event") {
		t.Fatalf("healthy subscriber blocked or duplicated while sibling pending recovery: %q", healthySaid)
	}
	sp.mu.Lock()
	targets := slices.Clone(tr.Targets)
	remoteStatus := sp.st.Workers["pending-remote"].Status
	pending := sp.startingRecoveryPending
	_, remoteDelivered := tr.Deliveries["pending-remote"]
	sp.mu.Unlock()
	if !slices.Equal(targets, []string{"pending-remote"}) ||
		remoteStatus != "starting" || !pending || remoteDelivered {
		t.Fatalf("unexpected multi-subscriber state: targets=%v remoteStatus=%q pending=%v remoteDelivered=%v",
			targets, remoteStatus, pending, remoteDelivered)
	}

	// Once remote recovers, pending-remote gets the deferred event and healthy-local gets no duplicate.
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
	failWS.Store(false)

	sp.mu.Lock()
	sp.startingRecovery.retryAt = time.Time{}
	sp.mu.Unlock()
	sp.tick(t.Context())
	sp.waitStartingRecovery(t.Context())
	sp.tick(t.Context())

	remote.mu.Lock()
	remoteSaid := append([]string{}, remote.panes["wR:p1"].said...)
	remote.mu.Unlock()
	local.mu.Lock()
	healthySaidAfter := append([]string{}, local.panes["wL:p1"].said...)
	local.mu.Unlock()
	if len(remoteSaid) != 1 || !strings.Contains(remoteSaid[0], "shared thread event") {
		t.Fatalf("recovered remote subscriber did not receive deferred event: %q", remoteSaid)
	}
	if len(healthySaidAfter) != 1 {
		t.Fatalf("healthy subscriber received duplicate after sibling recovered: %q", healthySaidAfter)
	}
}

func TestPendingRecoveryFilterDoesNotRaceWithReceiptReconcile(t *testing.T) {
	remote := newFakeHerdr(t)
	remote.ws["other"] = "foreign"
	remote.panes["other:p1"] = &fakePane{
		ws:     "other",
		name:   "pending-rem",
		kind:   "codex",
		status: "idle",
		screen: workerIdleScreen("codex"),
	}
	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)
	m.conn.dial = interceptHerdrDial(remote.dial, func(method string, _ map[string]any) error {
		if method == "workspace.list" {
			return errors.New("simulated remote workspace.list disconnect")
		}
		return nil
	})

	local := newFakeHerdr(t)
	// Slow pane.read slightly so reconcilePendingReceipts reads its live map
	// while the main tick continues into filterTickLiveLocked.
	h.local.conn.dial = interceptHerdrDial(local.dial, func(method string, _ map[string]any) error {
		if method == "pane.read" {
			time.Sleep(25 * time.Millisecond)
		}
		return nil
	})

	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.sup = sp

	local.ws["r"] = routerName
	local.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}
	local.ws["w2"] = "busy-local"
	local.panes["w2:p1"] = &fakePane{
		ws:     "w2",
		name:   "busy-local",
		kind:   "claude",
		status: "working",
		screen: "running task",
	}

	sp.st.Workers["pending-rem"] = &Worker{
		Name:        "pending-rem",
		Kind:        "claude",
		Machine:     m.ID,
		Thread:      mainThread,
		Status:      "starting",
		PaneID:      join("w1:p1", m.ID),
		WorkspaceID: join("w1", m.ID),
		CreatedAt:   time.Now().Add(-time.Minute),
	}
	sp.st.Workers["busy-local"] = &Worker{
		Name:        "busy-local",
		Kind:        "claude",
		Thread:      mainThread,
		Status:      "working",
		PaneID:      "w2:p1",
		WorkspaceID: "w2",
		CreatedAt:   time.Now().Add(-5 * time.Minute),
	}
	sp.startingRecoveryPending = true

	now := time.Now()
	tr := sp.Ingest("system", mainThread, routerName, "in-flight receipt", "", "busy-local", "busy-local")
	tr.Deliveries = map[string]deliveryAttempt{
		"busy-local": {
			At:   now,
			Pane: "w2:p1",
			ReadBack: &deliveryReadBack{
				Until:  now.Add(10 * time.Second),
				Reason: "pending readback",
			},
		},
	}

	for range 3 {
		sp.tick(t.Context())
	}
	sp.waitStartingRecovery(t.Context())

	sp.waitStartingRecovery(t.Context())
	// Wait for background reconciliation goroutine to complete before TempDir cleanup.
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		sp.mu.Lock()
		reconciling := sp.receiptReconciling
		sp.mu.Unlock()
		if !reconciling {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	sp.mu.Lock()
	remStatus, remPane := sp.st.Workers["pending-rem"].Status, sp.st.Workers["pending-rem"].PaneID
	sp.mu.Unlock()
	if remStatus != "starting" || remPane != join("w1:p1", m.ID) {
		t.Fatalf("pending-rem altered during concurrent reconcile: status=%q pane=%q", remStatus, remPane)
	}
}
