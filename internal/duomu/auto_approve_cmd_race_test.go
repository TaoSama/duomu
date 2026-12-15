package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func wrapHerdrConn(conn *herdrConn, f *fakeHerdr, intercept func(method string, params map[string]any) (dropAfterHandle bool)) {
	conn.dial = func(context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			var req struct {
				ID     string         `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.NewDecoder(server).Decode(&req); err != nil {
				return
			}
			drop := intercept(req.Method, req.Params)
			resp := map[string]any{"id": req.ID}
			out, err := f.handle(req.Method, req.Params)
			if err == errHangUp || drop {
				return
			}
			if err != nil {
				resp["error"] = err
			} else {
				resp["result"] = out
			}
			json.NewEncoder(server).Encode(resp)
		}()
		return client, nil
	}
}

func wrapHerdrDial(sp *Super, f *fakeHerdr, intercept func(method string, params map[string]any) (dropAfterHandle bool)) {
	wrapHerdrConn(sp.s.herdr.local.conn, f, intercept)
}

// TestAutoApproveCommandStopsWhenPausedDuringSecondRead verifies P1 #2:
// saving Paused=true (or AutoApproveCommand=false) via superSaveSettings while
// submitDialog's re-read is in flight must abort before chooseDialog sends keys.
func TestAutoApproveCommandStopsWhenPausedDuringSecondRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Settings)
	}{
		{"paused during read", func(s *Settings) { s.Paused = true }},
		{"disabled during read", func(s *Settings) { s.AutoApproveCommand = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("w1", "cmd", "worker-cmd", "agy", "/")
			f.panes[pane].screen, f.panes[pane].status = agyCommandDialog, "blocked"
			w := &Worker{Name: "worker-cmd", Kind: "agy", Thread: mainThread, PaneID: pane, Status: "blocked"}
			sp.st.Workers[w.Name] = w
			sp.st.Settings.AutoApproveCommand = true

			inSecondRead := make(chan struct{})
			releaseRead := make(chan struct{})
			var reads atomic.Int32
			wrapHerdrDial(sp, f, func(method string, params map[string]any) bool {
				if method == "pane.read" && params["pane_id"] == pane && reads.Add(1) == 2 {
					close(inSecondRead)
					<-releaseRead
				}
				return false
			})

			done := make(chan struct{})
			go func() {
				defer close(done)
				sp.workerDialog(context.Background(), w)
			}()

			<-inSecondRead
			cur := sp.settings()
			tc.mutate(&cur)
			body, _ := json.Marshal(map[string]any{"settings": cur})
			rec := httptest.NewRecorder()
			sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", bytes.NewReader(body)))
			if rec.Code != http.StatusOK {
				t.Fatalf("save settings status %d: %s", rec.Code, rec.Body.String())
			}
			close(releaseRead)
			<-done

			f.mu.Lock()
			keys := slices.Clone(f.panes[pane].sentKeys)
			f.mu.Unlock()
			if len(keys) != 0 {
				t.Fatalf("expected zero keys sent after %s, got %v", tc.name, keys)
			}
		})
	}
}

// TestAutoApproveCommandLostReceiptDoesNotDoubleSubmit verifies P1 #3:
// if keys are written and herdr closes the socket (EOF) before the receipt arrives,
// expiring dialogRedraw must not send option 2 a second time and leaves it to the human.
func TestAutoApproveCommandLostReceiptDoesNotDoubleSubmit(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	f.panes[w.PaneID].screen = agyCommandDialog
	sp.st.Settings.AutoApproveCommand = true

	var sentCount atomic.Int32
	wrapHerdrDial(sp, f, func(method string, params map[string]any) bool {
		if method == "pane.send_keys" && params["pane_id"] == w.PaneID {
			sentCount.Add(1)
			return true // close connection after keys are recorded (EOF lost receipt)
		}
		return false
	})

	ctx := context.Background()
	sp.workerDialog(ctx, w)

	// Simulate dialogRedraw expiring while the same screen is still visible.
	sp.mu.Lock()
	w.Status = "blocked"
	delete(sp.lastAnswer, w.PaneID)
	sp.mu.Unlock()
	sp.s.dialogs.mu.Lock()
	delete(sp.s.dialogs.panes, w.PaneID)
	sp.s.dialogs.mu.Unlock()

	sp.workerDialog(ctx, w)

	f.mu.Lock()
	keys := slices.Clone(f.panes[w.PaneID].sentKeys)
	f.mu.Unlock()
	if sentCount.Load() != 1 || !slices.Equal(keys, []string{"down", "enter"}) {
		t.Fatalf("lost receipt caused duplicate submit: attempts=%d keys=%v", sentCount.Load(), keys)
	}
	sp.mu.Lock()
	ask := sp.lastAskLocked(w.PaneID)
	sp.mu.Unlock()
	if ask == nil {
		t.Fatal("expected fallback human DialogAsk after unknown-outcome error")
	}
}

// TestAutoApproveOtherPanesDoesNotUnfoldCodexQueuedQuestion verifies P1 #5:
// scanning blocked non-worker panes must use a read-only detection probe and
// never send shift+left to expand a collapsed Codex queued question.
func TestAutoApproveOtherPanesDoesNotUnfoldCodexQueuedQuestion(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.AutoApproveCommand = true

	queued := readDialogFixture(t, "codex-question-queued")
	pane := f.add("w2", "codex-1", "codex-1", "codex", "/tmp/work")
	f.panes[pane].screen = queued
	f.panes[pane].unfolded = readDialogFixture(t, "codex-question-expanded")
	f.panes[pane].status = "blocked"

	kind := "codex"
	name := "codex-1"
	list := []Agent{{PaneID: pane, Name: &name, Agent: &kind, AgentStatus: "blocked"}}
	sp.autoApproveOtherPanes(context.Background(), list, "")

	f.mu.Lock()
	keys := slices.Clone(f.panes[pane].sentKeys)
	f.mu.Unlock()
	if len(keys) != 0 {
		t.Fatalf("collapsed Codex question must not be unfolded, got keys=%v", keys)
	}
}

// TestAutoApproveCommandSlowRedrawNoCardOrExtraTrigger verifies P1 #4 under concurrency:
// repeated blocked ticks after a confirmed success must keep 0 chat entries,
// 0 Router triggers and exactly one activity record.
func TestAutoApproveCommandSlowRedrawNoCardOrExtraTrigger(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	f.panes[w.PaneID].screen = agyCommandDialog
	sp.st.Settings.AutoApproveCommand = true
	ctx := context.Background()

	sp.workerDialog(ctx, w)

	var wg sync.WaitGroup
	for range 4 {
		sp.mu.Lock()
		w.Status = "blocked"
		delete(sp.lastAnswer, w.PaneID)
		sp.mu.Unlock()
		sp.s.dialogs.mu.Lock()
		delete(sp.s.dialogs.panes, w.PaneID)
		sp.s.dialogs.mu.Unlock()
		wg.Go(func() { sp.workerDialog(ctx, w) })
	}
	wg.Wait()

	f.mu.Lock()
	keys := slices.Clone(f.panes[w.PaneID].sentKeys)
	f.mu.Unlock()
	if !slices.Equal(keys, []string{"down", "enter"}) {
		t.Fatalf("expected single submission, got %v", keys)
	}
	sp.mu.Lock()
	entries, triggers := len(sp.st.Entries), len(sp.st.Triggers)
	sp.mu.Unlock()
	if entries != 0 || triggers != 0 {
		t.Fatalf("slow redraw created extra records: entries=%d triggers=%d", entries, triggers)
	}
	if got := countActivityKind(t, sp.db, "auto_approve"); got != 1 {
		t.Fatalf("concurrent slow redraw created %d auto_approve rows, want 1", got)
	}
}

// TestAutoApproveCommandRemoteRechecksSettings verifies that Paused or
// AutoApproveCommand changes during a remote pane's second read abort sending.
// Restricted changes deliberately do not stop automatic approval.
func TestAutoApproveCommandRemoteRechecksSettings(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mutate   func(*Super, *Worker)
		wantKeys []string
	}{
		{
			name: "paused during remote read",
			mutate: func(sp *Super, _ *Worker) {
				cur := sp.settings()
				cur.Paused = true
				body, _ := json.Marshal(map[string]any{"settings": cur})
				rec := httptest.NewRecorder()
				sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", bytes.NewReader(body)))
				if rec.Code != http.StatusOK {
					t.Fatalf("save settings status %d: %s", rec.Code, rec.Body.String())
				}
			},
		},
		{
			name: "disabled during remote read",
			mutate: func(sp *Super, _ *Worker) {
				cur := sp.settings()
				cur.AutoApproveCommand = false
				body, _ := json.Marshal(map[string]any{"settings": cur})
				rec := httptest.NewRecorder()
				sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", bytes.NewReader(body)))
				if rec.Code != http.StatusOK {
					t.Fatalf("save settings status %d: %s", rec.Code, rec.Body.String())
				}
			},
		},
		{
			name: "restricted during remote read still approves",
			mutate: func(sp *Super, w *Worker) {
				sp.mu.Lock()
				w.Restricted = true
				sp.mu.Unlock()
			},
			wantKeys: []string{"down", "enter"},
		},
		{
			name:     "unchanged remote read approves option 2",
			mutate:   func(*Super, *Worker) {},
			wantKeys: []string{"down", "enter"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			localPane := f.add("w1", "cmd", "worker-cmd", "agy", "/")
			f.panes[localPane].screen, f.panes[localPane].status = agyCommandDialog, "blocked"
			nodeRoutes := (&Server{herdr: sp.s.herdr, node: true}).NodeRoutes()
			hubHerdr, machine := remoteNode(t, f, nodeRoutes, true)
			sp.s.herdr = hubHerdr

			remotePane := join(localPane, machine.ID)
			w := &Worker{Name: "worker-cmd", Kind: "agy", Thread: mainThread, PaneID: remotePane, Machine: machine.ID, Status: "blocked"}
			sp.st.Workers[w.Name] = w
			sp.st.Settings.AutoApproveCommand = true

			inSecondRead := make(chan struct{})
			releaseRead := make(chan struct{})
			var reads atomic.Int32
			wrapHerdrConn(machine.conn, f, func(method string, params map[string]any) bool {
				if method == "pane.read" && params["pane_id"] == localPane && reads.Add(1) == 2 {
					close(inSecondRead)
					<-releaseRead
				}
				return false
			})

			done := make(chan struct{})
			go func() {
				defer close(done)
				sp.workerDialog(t.Context(), w)
			}()

			<-inSecondRead
			tc.mutate(sp, w)
			close(releaseRead)
			<-done

			f.mu.Lock()
			keys := slices.Clone(f.panes[localPane].sentKeys)
			f.mu.Unlock()
			if !slices.Equal(keys, tc.wantKeys) {
				t.Fatalf("%s: remote keys=%v, want %v", tc.name, keys, tc.wantKeys)
			}
		})
	}
}

// TestAutoApproveOtherPanesSlowReadDoesNotDelayRouterDelivery verifies r2 P1 #3:
// a hanging read on an unrelated blocked ordinary pane must neither delay an
// idle Router's queued delivery nor spawn duplicate scans across ticks.
func TestAutoApproveOtherPanesSlowReadDoesNotDelayRouterDelivery(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.AutoApproveCommand = true

	routerPane := f.add("w1", routerLabel, routerName, "claude", sp.routerDir())
	f.panes[routerPane].status = "idle"
	f.panes[routerPane].sim = true

	otherPane := f.add("w2", "codex-slow", "codex-slow", "codex", "/tmp/work")
	f.panes[otherPane].status = "blocked"
	f.panes[otherPane].screen = "Would you like to run the following command?\n  $ npm test\n" +
		"› 1. Yes, proceed\n" +
		"  2. Yes, and don't ask again for this command in this session\n" +
		"  3. No, and tell Codex what to do differently\n" +
		"  Press enter to confirm or esc to cancel"

	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, &Trigger{
		ID:     sp.st.nextID("t"),
		Source: "chat",
		Thread: mainThread,
		From:   "human",
		Text:   "ping router",
		At:     sp.now(),
		Action: "respond",
		Status: "queued",
	})
	sp.mu.Unlock()

	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var probeReads atomic.Int32
	wrapHerdrDial(sp, f, func(method string, params map[string]any) bool {
		if method == "pane.read" && params["pane_id"] == otherPane {
			if probeReads.Add(1) == 1 {
				close(probeStarted)
				<-releaseProbe
			}
		}
		return false
	})
	defer func() {
		select {
		case <-releaseProbe:
		default:
			close(releaseProbe)
		}
	}()

	// Tick 1 must deliver to the Router promptly while otherPane's read is still blocked.
	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		sp.tick(t.Context())
	}()

	select {
	case <-tickDone:
	case <-time.After(2 * time.Second):
		t.Fatal("slow ordinary-pane read blocked sp.tick and delayed Router delivery")
	}
	select {
	case <-probeStarted:
	case <-time.After(time.Second):
		t.Fatal("expected background probe for blocked ordinary pane to start")
	}

	f.mu.Lock()
	routerPrompts := len(f.panes[routerPane].said)
	f.mu.Unlock()
	if routerPrompts != 1 {
		t.Fatalf("expected Router delivery while slow ordinary pane is blocked, got prompts=%d", routerPrompts)
	}

	// Tick 2 while the first probe is still blocked must not launch a duplicate scan.
	sp.tick(t.Context())
	if got := probeReads.Load(); got != 1 {
		t.Fatalf("expected single in-flight probe across ticks, got %d reads", got)
	}

	// Releasing the slow read lets the background probe finish and approve option 2.
	close(releaseProbe)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		keys := slices.Clone(f.panes[otherPane].sentKeys)
		f.mu.Unlock()
		sp.mu.Lock()
		probing := sp.lastAutoApprove[otherPane].probing
		sp.mu.Unlock()
		if slices.Equal(keys, []string{"down", "enter"}) && !probing {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.mu.Lock()
	keys := slices.Clone(f.panes[otherPane].sentKeys)
	f.mu.Unlock()
	t.Fatalf("background probe did not complete cleanly after release: keys=%v", keys)
}
