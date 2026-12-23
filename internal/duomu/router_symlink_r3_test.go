package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// R3 P1-1: Rekeying h.located must preserve each live pane's original rawCwd
// so clearing or changing RealHome on a later reconnect restores the exact
// physical-path index for both single-pane and post-collision fallback cases.
func TestRekeyLocatedRestoresRawCwdWhenRealHomeCleared(t *testing.T) {
	const (
		machine     = "node-r3-raw"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		logicalDir  = "/home/testuser/.duomu/router"
		physicalDir = "/data/home/testuser/.duomu/router"
	)

	t.Run("single_pane_roundtrip", func(t *testing.T) {
		localF := newFakeHerdr(t)
		remoteF := newFakeHerdr(t)
		sp := newRouterTestSuper(t, localF)
		h := sp.s.herdr

		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 1,
		})
		pane := join(remoteF.add("w1", routerLabel, routerName, "claude", physicalDir), machine)
		if _, _, err := h.AgentsListed(t.Context()); err != nil {
			t.Fatalf("AgentsListed: %v", err)
		}

		// Reconnect with RealHome populated: folds onto logicalDir.
		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 2,
		})
		if got := h.listedPaneAt(agentLocation{routerName, machine, logicalDir}); got != pane {
			t.Fatalf("after adding RealHome: logical lookup = %q, want %q", got, pane)
		}
		if got := h.listedPaneAt(agentLocation{routerName, machine, physicalDir}); got != pane {
			t.Fatalf("after adding RealHome: physical lookup = %q, want %q", got, pane)
		}

		// Reconnect with RealHome cleared: must restore physicalDir key.
		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 3,
		})
		if got := h.listedPaneAt(agentLocation{routerName, machine, physicalDir}); got != pane {
			t.Fatalf("after clearing RealHome: physical lookup = %q, want %q", got, pane)
		}
	})

	t.Run("started_with_real_home_then_cleared", func(t *testing.T) {
		localF := newFakeHerdr(t)
		remoteF := newFakeHerdr(t)
		sp := newRouterTestSuper(t, localF)
		h := sp.s.herdr

		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 1,
		})
		pane := join(remoteF.add("w1", routerLabel, routerName, "claude", physicalDir), machine)
		if _, _, err := h.AgentsListed(t.Context()); err != nil {
			t.Fatalf("AgentsListed: %v", err)
		}

		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 2,
		})
		if got := h.listedPaneAt(agentLocation{routerName, machine, physicalDir}); got != pane {
			t.Fatalf("after clearing RealHome: physical lookup = %q, want %q", got, pane)
		}
	})

	t.Run("collision_delete_winner_then_clear_real_home", func(t *testing.T) {
		deleteCases := []struct {
			name string
			fn   func(h *Herdr, winner, fallback string)
		}{
			{"forgetLiveName", func(h *Herdr, winner, _ string) { h.forgetLiveName(winner, "dup") }},
			{"forgetRememberedName", func(h *Herdr, winner, _ string) { h.forgetRememberedName(winner, "dup") }},
			{"forgetRememberedNameOnMachine", func(h *Herdr, _, fallback string) {
				h.forgetRememberedNameOnMachine(machine, "dup", map[string]bool{fallback: true})
			}},
		}
		for _, tc := range deleteCases {
			t.Run(tc.name, func(t *testing.T) {
				localF := newFakeHerdr(t)
				remoteF := newFakeHerdr(t)
				sp := newRouterTestSuper(t, localF)
				h := sp.s.herdr

				h.attach(&Machine{
					ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
					conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 1,
				})
				canonPane := join(remoteF.add("wCanon", "dup-canon", "dup", "claude", logicalDir), machine)
				oldPane := join(remoteF.add("wOld", "dup-old", "dup", "claude", physicalDir), machine)
				if _, _, err := h.AgentsListed(t.Context()); err != nil {
					t.Fatalf("AgentsListed: %v", err)
				}

				h.attach(&Machine{
					ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
					conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 2,
				})
				tc.fn(h, canonPane, oldPane)

				// Clear RealHome on next reconnect: surviving physical pane must re-index under physicalDir.
				h.attach(&Machine{
					ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
					conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 3,
				})
				if got := h.listedPaneAt(agentLocation{"dup", machine, physicalDir}); got != oldPane {
					t.Fatalf("after deleting winner and clearing RealHome: physical lookup = %q, want %q", got, oldPane)
				}
			})
		}
	})

	t.Run("collision_keep_both_then_clear_real_home", func(t *testing.T) {
		localF := newFakeHerdr(t)
		remoteF := newFakeHerdr(t)
		sp := newRouterTestSuper(t, localF)
		h := sp.s.herdr

		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 1,
		})
		canonPane := join(remoteF.add("wCanon", "dup-canon", "dup", "claude", logicalDir), machine)
		oldPane := join(remoteF.add("wOld", "dup-old", "dup", "claude", physicalDir), machine)
		if _, _, err := h.AgentsListed(t.Context()); err != nil {
			t.Fatalf("AgentsListed: %v", err)
		}

		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 2,
		})
		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 3,
		})
		if got := h.listedPaneAt(agentLocation{"dup", machine, logicalDir}); got != canonPane {
			t.Fatalf("after clearing RealHome: logical lookup = %q, want %q", got, canonPane)
		}
		if got := h.listedPaneAt(agentLocation{"dup", machine, physicalDir}); got != oldPane {
			t.Fatalf("after clearing RealHome: physical lookup = %q, want %q", got, oldPane)
		}
	})
}

// R3 P1-2: Concurrent reconnects toggling RealHome must never cause
// hasPendingWorktreeReservationLocked or isWorktreeReclaimingLocked to miss an
// identical path due to taking two separate (Home, RealHome) snapshots.
func TestWorktreeReservationConcurrentReconnectRealHomeNoMiss(t *testing.T) {
	localF := newFakeHerdr(t)
	remoteF := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localF)
	h := sp.s.herdr

	const (
		machine    = "node-r3-wt"
		remoteHome = "/home/testuser"
		remoteReal = "/data/home/testuser"
		physicalWT = "/data/home/testuser/repo-wt"
		reclaimWT  = "/data/home/testuser/repo-reclaim"
	)

	h.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
		conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 1,
	})

	sp.mu.Lock()
	reserveKey, err := sp.reserveWorktreeDirLocked(machine, physicalWT)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("reserveWorktreeDirLocked: %v", err)
	}
	sp.worktreeReclaiming = map[string]bool{worktreeKey(machine, reclaimWT): true}
	sp.mu.Unlock()
	defer func() {
		sp.mu.Lock()
		sp.releaseWorktreeDirLocked(reserveKey)
		delete(sp.worktreeReclaiming, worktreeKey(machine, reclaimWT))
		sp.mu.Unlock()
	}()

	var (
		done          atomic.Bool
		pendingMisses atomic.Int64
		reclaimMisses atomic.Int64
		wg            sync.WaitGroup
	)
	const readers = 4
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for !done.Load() {
				sp.mu.Lock()
				if idx%2 == 0 {
					if !sp.hasPendingWorktreeReservationLocked(machine, physicalWT) {
						pendingMisses.Add(1)
					}
				} else {
					if !sp.isWorktreeReclaimingLocked(machine, reclaimWT) {
						reclaimMisses.Add(1)
					}
				}
				sp.mu.Unlock()
			}
		}(i)
	}

	for iter := uint64(2); iter <= 1500; iter++ {
		realHome := remoteReal
		if iter%2 == 1 {
			realHome = ""
		}
		h.attach(&Machine{
			ID: machine, Name: machine, Home: remoteHome, RealHome: realHome, Online: true,
			conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: iter,
		})
		if iter%16 == 0 {
			runtime.Gosched()
		}
	}

	done.Store(true)
	wg.Wait()

	if n := pendingMisses.Load(); n != 0 {
		t.Fatalf("hasPendingWorktreeReservationLocked missed identical physical path %d times during concurrent RealHome toggles", n)
	}
	if n := reclaimMisses.Load(); n != 0 {
		t.Fatalf("isWorktreeReclaimingLocked missed identical physical path %d times during concurrent RealHome toggles", n)
	}

	// Reserving physicalWT while RealHome is set must still match physicalWT
	// after a subsequent reconnect clears RealHome.
	h.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
		conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 2000,
	})
	const physicalWT2 = "/data/home/testuser/repo-wt-2"
	sp.mu.Lock()
	reserveKey2, err := sp.reserveWorktreeDirLocked(machine, physicalWT2)
	sp.mu.Unlock()
	if err != nil {
		t.Fatalf("reserveWorktreeDirLocked(physicalWT2): %v", err)
	}
	defer func() {
		sp.mu.Lock()
		sp.releaseWorktreeDirLocked(reserveKey2)
		sp.mu.Unlock()
	}()

	h.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: "", Online: true,
		conn: &herdrConn{dial: remoteF.dial}, snap: &listSnap{}, epoch: 2001,
	})
	sp.mu.Lock()
	stillReserved := sp.hasPendingWorktreeReservationLocked(machine, physicalWT2)
	sp.mu.Unlock()
	if !stillReserved {
		t.Fatalf("hasPendingWorktreeReservationLocked(%q) = false after clearing RealHome, want true", physicalWT2)
	}
}

// R4 P1: When RealHome is already active and a live list registers a logical
// pane followed by a same-named physical pane (so the physical pane is the
// current winner), reconnecting with the same (Home, RealHome) must preserve
// the existing winner/fallback order instead of promoting the logical fallback.
func TestRekeyLocatedSameKeyReconnectPreservesRegistrationOrder(t *testing.T) {
	const (
		machine     = "node-r4-ord"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		logicalDir  = "/home/testuser/.duomu/router"
		physicalDir = "/data/home/testuser/.duomu/router"
		logPane     = "wLog:p1@node-r4-ord"
		phyPane     = "wPhy:p1@node-r4-ord"
	)

	// Serve deterministic agent.list order: logical pane first, physical pane second.
	orderedDial := func(ctx context.Context) (net.Conn, error) {
		c, s := net.Pipe()
		go func() {
			defer s.Close()
			sc := bufio.NewScanner(s)
			for sc.Scan() {
				var req struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(sc.Bytes(), &req) != nil {
					return
				}
				var res any
				switch req.Method {
				case "agent.list":
					res = map[string]any{"agents": []map[string]any{
						{"pane_id": "wLog:p1", "workspace_id": "wLog", "name": "dup", "agent": "claude", "cwd": logicalDir, "agent_status": "idle", "interactive_ready": true},
						{"pane_id": "wPhy:p1", "workspace_id": "wPhy", "name": "dup", "agent": "claude", "cwd": physicalDir, "agent_status": "idle", "interactive_ready": true},
					}}
				case "pane.list":
					res = map[string]any{"panes": []map[string]any{}}
				case "workspace.list":
					res = map[string]any{"workspaces": []map[string]any{}}
				default:
					res = map[string]any{}
				}
				b, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": res})
				_, _ = s.Write(append(b, '\n'))
			}
		}()
		return c, nil
	}

	localF := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localF)
	h := sp.s.herdr

	h.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
		conn: &herdrConn{dial: orderedDial}, snap: &listSnap{}, epoch: 1,
	})
	if _, _, err := h.AgentsListed(t.Context()); err != nil {
		t.Fatalf("AgentsListed: %v", err)
	}

	if got := h.listedPaneAt(agentLocation{"dup", machine, logicalDir}); got != phyPane {
		t.Fatalf("before reconnect: logical lookup = %q, want physical winner %q", got, phyPane)
	}
	if got := h.listedPaneAt(agentLocation{"dup", machine, physicalDir}); got != phyPane {
		t.Fatalf("before reconnect: physical lookup = %q, want physical winner %q", got, phyPane)
	}

	// Reconnect with identical (Home, RealHome) — no list refresh, no pane close.
	h.attach(&Machine{
		ID: machine, Name: machine, Home: remoteHome, RealHome: remoteReal, Online: true,
		conn: &herdrConn{dial: orderedDial}, snap: &listSnap{}, epoch: 2,
	})
	if got := h.listedPaneAt(agentLocation{"dup", machine, logicalDir}); got != phyPane {
		t.Fatalf("after same-metadata reconnect: logical lookup = %q, want physical winner %q", got, phyPane)
	}
	if got := h.listedPaneAt(agentLocation{"dup", machine, physicalDir}); got != phyPane {
		t.Fatalf("after same-metadata reconnect: physical lookup = %q, want physical winner %q", got, phyPane)
	}

	// Deleting the physical winner must still expose the logical fallback.
	h.forgetLiveName(phyPane, "dup")
	if got := h.listedPaneAt(agentLocation{"dup", machine, logicalDir}); got != logPane {
		t.Fatalf("after deleting physical winner: logical lookup = %q, want fallback %q", got, logPane)
	}
	if got := h.listedPaneAt(agentLocation{"dup", machine, physicalDir}); got != logPane {
		t.Fatalf("after deleting physical winner: physical lookup = %q, want fallback %q", got, logPane)
	}
}
