package duomu

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// P1-1: A pending worktree reservation recorded before a node reconnects with
// RealHome must still block non-dry-run reclamation and populate BusyPaths.
func TestWorktreeReservationSurvivesReconnectRealHome(t *testing.T) {
	localF := newFakeHerdr(t)
	remoteF := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localF)

	const (
		machine     = "node-wt"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		logicalWT   = "/home/testuser/repo-wt"
		physicalWT  = "/data/home/testuser/repo-wt"
		logicalDir  = "/home/testuser/.duomu/router"
	)

	var (
		mu             sync.Mutex
		nonDryRunCalls int
		dryRunBusy     map[string]string
	)
	newNodeClient := func() *http.Client {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost && r.URL.Path == nodeWorktreeReclaimPath {
					var req worktreeReclaimRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					mu.Lock()
					if req.DryRun {
						dryRunBusy = req.BusyPaths
					} else {
						nonDryRunCalls++
					}
					mu.Unlock()
					b, _ := json.Marshal(worktreeReclaimResult{Gate: worktreeGateActiveUse, Reason: "mock"})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(b)), Header: make(http.Header)}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
			}),
		}
	}

	// Initial connection: RealHome is empty.
	sp.s.herdr.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
		conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 1, client: newNodeClient(),
	})

	now := time.Now()
	wt := ManagedWorktree{
		Machine: machine, Repo: "/home/testuser/repo", Path: logicalWT,
		Managed: true, WorktreeID: "wt-1", CreatedAt: now,
	}
	sp.mu.Lock()
	sp.registerManagedWorktreeLocked(&wt)
	reserveKey, err := sp.reserveWorktreeDirLocked(machine, physicalWT)
	sp.mu.Unlock()
	if err != nil {
		t.Fatalf("reserveWorktreeDirLocked: %v", err)
	}
	defer func() {
		sp.mu.Lock()
		sp.releaseWorktreeDirLocked(reserveKey)
		sp.mu.Unlock()
	}()

	// Reconnect now advertises RealHome.
	sp.s.herdr.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
		conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 2, client: newNodeClient(),
	})

	sp.mu.Lock()
	hasPending := sp.hasPendingWorktreeReservationLocked(machine, logicalWT)
	sp.mu.Unlock()
	if !hasPending {
		t.Fatalf("hasPendingWorktreeReservationLocked(%q, %q) = false after reconnect with RealHome, want true", machine, logicalWT)
	}

	res := sp.evaluateAndReclaimRecord(t.Context(), wt, false, false)
	if res.Gate != worktreeGateActiveUse {
		t.Fatalf("non-dry-run reclaim gate = %q (%s), want %q", res.Gate, res.Reason, worktreeGateActiveUse)
	}
	mu.Lock()
	calls := nonDryRunCalls
	mu.Unlock()
	if calls != 0 {
		t.Fatalf("non-dry-run reclaim sent %d request(s) to node despite pending physical reservation", calls)
	}

	_ = sp.evaluateAndReclaimRecord(t.Context(), wt, true, false)
	mu.Lock()
	busy := dryRunBusy
	mu.Unlock()
	if len(busy) == 0 {
		t.Fatalf("dry-run reclaim sent empty BusyPaths after reconnect with RealHome")
	}
	_ = logicalDir
}

// P1-2: Distinct real directories differing only by trailing space ("router" vs
// "router ") must never be treated as the same path or matched as Router.
func TestPathMatchPreservesTrailingSpaceDirNames(t *testing.T) {
	linkHome, realHome := newSymlinkHomeFixture(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	routerLogical := filepath.Join(linkHome, ".duomu", "router")
	routerPhysical := filepath.Join(realHome, ".duomu", "router")
	spacedPhysical := filepath.Join(realHome, ".duomu", "router ")
	if err := os.MkdirAll(routerPhysical, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(spacedPhysical, 0o700); err != nil {
		t.Fatal(err)
	}

	sp.dir = filepath.Join(linkHome, ".duomu")
	sp.s.home = linkHome
	sp.s.herdr.mu.Lock()
	sp.s.herdr.local.Home = linkHome
	sp.s.herdr.local.RealHome = realHome
	sp.s.herdr.mu.Unlock()

	if sp.s.herdr.samePath("", spacedPhysical, routerLogical) {
		t.Fatalf("local samePath falsely matched trailing-space dir %q with %q", spacedPhysical, routerLogical)
	}

	// An unrelated agent named "collie" in "router " must NOT be recognized as Router.
	f.add("wSpaced", "other", routerName, "claude", spacedPhysical)
	live, ok := sp.liveAgents(t.Context())
	if !ok {
		t.Fatal("liveAgents failed")
	}
	if a, found := live[routerName]; found {
		t.Fatalf("liveAgents falsely adopted trailing-space dir pane %+v as Router", a)
	}
	if got := sp.routerPane(t.Context()); got != "" {
		t.Fatalf("routerPane() = %q for trailing-space dir, want empty", got)
	}

	// Remote machine: trailing space must also stay distinct across foldRealHome.
	remoteF := newFakeHerdr(t)
	attachFakeRemoteMachine(t, sp, "node-sp", "/home/testuser", "/data/home/testuser", remoteF, "/home/testuser/.duomu/router")
	if sp.s.herdr.samePath("node-sp", "/data/home/testuser/.duomu/router ", "/home/testuser/.duomu/router") {
		t.Fatalf("remote samePath falsely matched trailing-space dir")
	}
}

// P1-3: Reconnecting a node with newly populated RealHome must rekey existing
// h.located entries immediately so listedPaneAt never has an empty lookup window.
func TestListedPaneAtSurvivesReconnectAddingRealHome(t *testing.T) {
	localF := newFakeHerdr(t)
	remoteF := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localF)

	const (
		machine     = "node-rk"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		logicalDir  = "/home/testuser/.duomu/router"
		physicalDir = "/data/home/testuser/.duomu/router"
	)

	// Connect initially with RealHome == "".
	sp.s.herdr.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
		conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 1,
	})
	sp.mu.Lock()
	sp.setRouterOn(machine, "")
	sp.mu.Unlock()
	sp.rsync.mu.Lock()
	sp.rsync.machine = machine
	sp.rsync.dir = logicalDir
	sp.rsync.mu.Unlock()

	paneLocal := remoteF.add("w1", routerLabel, routerName, "claude", physicalDir)
	paneFull := join(paneLocal, machine)

	// Populate h.located under physicalDir (because RealHome is still "").
	if _, _, err := sp.s.herdr.AgentsListed(t.Context()); err != nil {
		t.Fatalf("AgentsListed: %v", err)
	}

	// Reconnect node with RealHome populated — NO new AgentsListed yet!
	sp.s.herdr.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
		conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 2,
	})

	if got := sp.s.herdr.listedPaneAt(agentLocation{routerName, machine, logicalDir}); got != paneFull {
		t.Fatalf("listedPaneAt(logical) after reconnect = %q, want %q", got, paneFull)
	}
	if got := sp.s.herdr.listedPaneAt(agentLocation{routerName, machine, physicalDir}); got != paneFull {
		t.Fatalf("listedPaneAt(physical) after reconnect = %q, want %q", got, paneFull)
	}
	sp.mu.Lock()
	gotListed := sp.listedRouterPaneLocked()
	sp.mu.Unlock()
	if gotListed != paneFull {
		t.Fatalf("listedRouterPaneLocked() after reconnect = %q, want %q", gotListed, paneFull)
	}

	// Collision determinism: if an already-canonical entry and an unnormalized
	// entry both exist for the same machine, reconnecting keeps the canonical entry.
	h := sp.s.herdr
	h.mu.Lock()
	h.located[agentLocation{"dup", machine, logicalDir}] = "wCanon:p1@" + machine
	h.located[agentLocation{"dup", machine, physicalDir}] = "wOld:p1@" + machine
	h.mu.Unlock()
	h.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
		conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 3,
	})
	if got := h.listedPaneAt(agentLocation{"dup", machine, logicalDir}); got != "wCanon:p1@"+machine {
		t.Fatalf("rekey collision kept %q, want canonical pane wCanon:p1@%s", got, machine)
	}
}

// P1-4: When queued triggers exist and the target machine answers online with
// no Router pane, consecutive ticks must emit a deduplicated warning and clear
// it once Router recovers.
func TestTickWarnsDeduplicatedWhenRouterMissingOnOnlineNode(t *testing.T) {
	localF := newFakeHerdr(t)
	remoteF := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localF)

	const (
		machine     = "node-warn"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		logicalDir  = "/home/testuser/.duomu/router"
		physicalDir = "/data/home/testuser/.duomu/router"
	)

	attachFakeRemoteMachine(t, sp, machine, remoteHome, remoteReal, remoteF, logicalDir)
	sp.mu.Lock()
	sp.st.Settings.RouterMachine = machine
	sp.setRouterOn(machine, "")
	// Prevent ensureRouter from launching a pane during the missing-Router ticks.
	sp.routerLaunchAt = time.Now()
	sp.mu.Unlock()
	sp.rsync.mu.Lock()
	sp.rsync.machine = machine
	sp.rsync.dir = logicalDir
	sp.rsync.mu.Unlock()

	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	tr1 := newQueuedRouterTrigger("t20", "waiting while router absent")
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, tr1)
	sp.mu.Unlock()

	// Two consecutive ticks on an online answering node with no Router pane:
	// must warn exactly once (deduplicated).
	sp.tick(t.Context())
	sp.tick(t.Context())
	if got := strings.Count(buf.String(), "router delivery skipped:"); got != 1 {
		t.Fatalf("missing-router warning count after 2 ticks = %d, want 1; log:\n%s", got, buf.String())
	}

	// Bring Router pane online: tick delivers and clears the dedup key.
	paneLocal := remoteF.add("w1", routerLabel, routerName, "claude", physicalDir)
	remoteF.panes[paneLocal].sim = true
	sp.tick(t.Context())

	remoteF.mu.Lock()
	delivered := len(remoteF.panes[paneLocal].said)
	remoteF.mu.Unlock()
	if delivered != 1 {
		t.Fatalf("delivered prompts after Router came online = %d, want 1", delivered)
	}

	// Remove Router pane again and queue a new trigger: next 2 ticks must warn once more.
	remoteF.mu.Lock()
	delete(remoteF.panes, paneLocal)
	delete(remoteF.ws, "w1")
	remoteF.mu.Unlock()
	sp.mu.Lock()
	sp.routerLaunchAt = time.Now()
	sp.st.Triggers = append(sp.st.Triggers, newQueuedRouterTrigger("t21", "waiting after router vanished"))
	sp.mu.Unlock()

	sp.tick(t.Context())
	sp.tick(t.Context())
	if got := strings.Count(buf.String(), "router delivery skipped:"); got != 2 {
		t.Fatalf("missing-router warning count after recovery & second outage = %d, want 2; log:\n%s", got, buf.String())
	}
}

// R2 P1-1: Rekeying colliding physical/logical live panes on reconnect must
// retain the fallback pane so deleting the canonical winner exposes it for
// both logical and physical lookups.
func TestRekeyLocatedCollisionPreservesFallbackPane(t *testing.T) {
	const (
		machine     = "node-r2-col"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		logicalDir  = "/home/testuser/.duomu/router"
		physicalDir = "/data/home/testuser/.duomu/router"
	)

	cases := []struct {
		name         string
		deleteWinner func(h *Herdr, winner, fallback string)
	}{
		{
			name: "forgetLiveName",
			deleteWinner: func(h *Herdr, winner, _ string) {
				h.forgetLiveName(winner, "dup")
			},
		},
		{
			name: "forgetRememberedName",
			deleteWinner: func(h *Herdr, winner, _ string) {
				h.forgetRememberedName(winner, "dup")
			},
		},
		{
			name: "forgetRememberedNameOnMachine",
			deleteWinner: func(h *Herdr, _, fallback string) {
				h.forgetRememberedNameOnMachine(machine, "dup", map[string]bool{fallback: true})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			localF := newFakeHerdr(t)
			remoteF := newFakeHerdr(t)
			sp := newRouterTestSuper(t, localF)
			h := sp.s.herdr

			// Initial connect without RealHome so logicalDir and physicalDir
			// are indexed as two distinct live panes.
			h.attach(&Machine{
				ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
				conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 1,
			})
			canonPane := join(remoteF.add("wCanon", "dup-canon", "dup", "claude", logicalDir), machine)
			oldPane := join(remoteF.add("wOld", "dup-old", "dup", "claude", physicalDir), machine)
			if _, _, err := h.AgentsListed(t.Context()); err != nil {
				t.Fatalf("AgentsListed: %v", err)
			}

			// Reconnect adds RealHome, triggering rekeyLocatedLocked collision.
			h.attach(&Machine{
				ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
				conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 2,
			})
			if got := h.listedPaneAt(agentLocation{"dup", machine, logicalDir}); got != canonPane {
				t.Fatalf("before deleting winner: logical lookup = %q, want %q", got, canonPane)
			}
			if got := h.listedPaneAt(agentLocation{"dup", machine, physicalDir}); got != canonPane {
				t.Fatalf("before deleting winner: physical lookup = %q, want %q", got, canonPane)
			}

			// Delete the canonical winner; the still-live fallback pane must
			// immediately answer both logical and physical lookups.
			tc.deleteWinner(h, canonPane, oldPane)
			if got := h.listedPaneAt(agentLocation{"dup", machine, logicalDir}); got != oldPane {
				t.Fatalf("after deleting winner: logical lookup = %q, want fallback %q", got, oldPane)
			}
			if got := h.listedPaneAt(agentLocation{"dup", machine, physicalDir}); got != oldPane {
				t.Fatalf("after deleting winner: physical lookup = %q, want fallback %q", got, oldPane)
			}
			if !h.hasName("dup") {
				t.Fatalf("hasName(dup) = false while fallback pane %q is still live", oldPane)
			}

			// Deleting the fallback pane as well clears the entry completely.
			h.forgetLiveName(oldPane, "dup")
			h.forgetRememberedName(oldPane, "dup")
			if got := h.listedPaneAt(agentLocation{"dup", machine, logicalDir}); got != "" {
				t.Fatalf("after deleting fallback: logical lookup = %q, want empty", got)
			}
			if got := h.listedPaneAt(agentLocation{"dup", machine, physicalDir}); got != "" {
				t.Fatalf("after deleting fallback: physical lookup = %q, want empty", got)
			}
		})
	}
}

// R2 P1-2: Concurrent listedPaneAt lookups during reconnects that populate
// RealHome and rekey h.located must never observe a transient empty result.
func TestListedPaneAtConcurrentReconnectRealHomeNoEmpty(t *testing.T) {
	localF := newFakeHerdr(t)
	remoteF := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localF)
	h := sp.s.herdr

	const (
		machine     = "node-r2-race"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		logicalDir  = "/home/testuser/.duomu/router"
		physicalDir = "/data/home/testuser/.duomu/router"
		paneFull    = "w1:p1@node-r2-race"
		paneLogical = "w2:p1@node-r2-race"
	)

	h.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
		conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 1,
	})
	h.mu.Lock()
	h.located = map[agentLocation]string{
		{routerName, machine, physicalDir}:    paneFull,
		{"logical-only", machine, logicalDir}: paneLogical,
	}
	h.locatedEntries = nil
	h.mu.Unlock()

	var (
		done         atomic.Bool
		emptyLookups atomic.Int64
		wg           sync.WaitGroup
	)
	const readers = 4
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for !done.Load() {
				if idx%2 == 0 {
					if got := h.listedPaneAt(agentLocation{routerName, machine, physicalDir}); got != paneFull {
						emptyLookups.Add(1)
					}
				} else {
					if got := h.listedPaneAt(agentLocation{"logical-only", machine, logicalDir}); got != paneLogical {
						emptyLookups.Add(1)
					}
				}
			}
		}(i)
	}

	// Repeatedly atomically reset to the pre-RealHome state and reconnect with
	// RealHome populated so readers hammer the exact rekey transition window.
	for iter := uint64(2); iter <= 600; iter++ {
		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: iter,
		})
		if got := h.listedPaneAt(agentLocation{routerName, machine, logicalDir}); got != paneFull {
			done.Store(true)
			wg.Wait()
			t.Fatalf("iter %d: logical lookup after reconnect = %q, want %q", iter, got, paneFull)
		}
		if got := h.listedPaneAt(agentLocation{"logical-only", machine, physicalDir}); got != paneLogical {
			done.Store(true)
			wg.Wait()
			t.Fatalf("iter %d: physical lookup for logical pane after reconnect = %q, want %q", iter, got, paneLogical)
		}
		h.mu.Lock()
		h.remote[machine] = &Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: iter,
		}
		h.located = map[agentLocation]string{
			{routerName, machine, physicalDir}:    paneFull,
			{"logical-only", machine, logicalDir}: paneLogical,
		}
		h.locatedEntries = nil
		h.mu.Unlock()
		runtime.Gosched()
	}

	done.Store(true)
	wg.Wait()

	if n := emptyLookups.Load(); n != 0 {
		t.Fatalf("concurrent listedPaneAt observed %d transient empty/mismatched lookups during RealHome reconnects", n)
	}
}
