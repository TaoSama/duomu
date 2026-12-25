package duomu

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRouterBusyCancelRevokesLoginConfirmation(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w1", routerLabel, routerName, "codex", sp.routerDir())
	sp.mu.Lock()
	sp.noteRouterLoginPaneLocked(pane, "w1", "")
	sp.routerRestarting = true
	sp.mu.Unlock()

	body := fmt.Sprintf("{\"pane_id\":%q}", pane)
	busy := requestCancelStartup(sp, body)
	if code, _ := decodeErrorJSON(t, busy); busy.Code != http.StatusConflict || code != "router_busy" {
		t.Fatalf("busy cancellation = %d %s, want 409/router_busy", busy.Code, busy.Body.String())
	}
	sp.mu.Lock()
	sp.routerRestarting = false
	sp.mu.Unlock()
	f.mu.Lock()
	delete(f.panes, pane)
	delete(f.ws, "w1")
	f.mu.Unlock()

	replay := requestCancelStartup(sp, body)
	if replay.Code != http.StatusConflict {
		t.Fatalf("dead pane replay = %d %s, want 409", replay.Code, replay.Body.String())
	}
	sp.mu.Lock()
	paused := sp.routerStartupCancelled
	sp.mu.Unlock()
	if paused {
		t.Fatal("dead pane replay paused Router after busy 409")
	}
}

func TestRouterAskDoesNotRestoreRevokedLoginConfirmation(t *testing.T) {
	for _, change := range []string{"busy 409", "working", "idle", "new generation", "new session", "submitted", "ordinary approval", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("w1", routerLabel, routerName, "codex", sp.routerDir())
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = codexLoginScreen
			// Prime the status cache so the gated pane.read belongs to GET ask,
			// rather than the list probe's asynchronous status refresh.
			now := time.Now()
			h := sp.s.herdr
			h.nowFn = func() time.Time { return now }
			if !h.storeAskCheck(pane, h.askGeneration(pane), askCheck{at: now, from: "blocked", status: "blocked"}) {
				t.Fatal("could not prime pane status")
			}
			if res := sp.liveAgentsDetailed(t.Context()); !res.ok || res.byName[routerName].Pane != pane {
				t.Fatalf("Router not listed: %+v", res)
			}
			if change == "submitted" {
				if _, err := sp.s.submitDialog(t.Context(), pane, dialogSelection{Choice: "1"}, false); err != nil {
					t.Fatalf("submit login choice: %v", err)
				}
				if !h.storeAskCheck(pane, h.askGeneration(pane), askCheck{at: now, from: "blocked", status: "blocked"}) {
					t.Fatal("could not prime pane status after login choice")
				}
			}
			readEntered, readGate := make(chan struct{}, 1), make(chan struct{})
			f.mu.Lock()
			f.readEntered, f.readGate = readEntered, readGate
			if change == "new session" {
				f.panes[pane].session = "new-session"
			}
			if change == "ordinary approval" {
				f.panes[pane].screen = bashApprovalScr
				sp.mu.Lock()
				sp.noteRouterLoginPaneLocked(pane, "w1", "")
				sp.mu.Unlock()
			}
			f.mu.Unlock()
			released := false
			defer func() {
				if !released {
					close(readGate)
				}
			}()

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/panes/"+pane+"/ask", nil).WithContext(t.Context())
			req.SetPathValue("id", pane)
			done := make(chan struct{})
			go func() {
				defer close(done)
				sp.s.paneAsk(rec, req)
			}()
			select {
			case <-readEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("paneAsk did not reach terminal read")
			}

			switch change {
			case "busy 409":
				sp.mu.Lock()
				sp.routerRestarting = true
				sp.mu.Unlock()
				busy := requestCancelStartup(sp, fmt.Sprintf("{\"pane_id\":%q}", pane))
				if code, _ := decodeErrorJSON(t, busy); busy.Code != http.StatusConflict || code != "router_busy" {
					t.Fatalf("busy cancellation = %d %s, want 409/router_busy", busy.Code, busy.Body.String())
				}
				sp.mu.Lock()
				sp.routerRestarting = false
				sp.mu.Unlock()
			case "working", "idle":
				sp.mu.Lock()
				sp.lastRouterLive.agent.Status = change
				sp.mu.Unlock()
			case "new generation":
				sp.mu.Lock()
				sp.advanceRouterLaunchGenLocked()
				sp.mu.Unlock()
			}
			close(readGate)
			released = true
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("paneAsk did not finish after terminal read")
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("paneAsk = %d %s, want 200", rec.Code, rec.Body.String())
			}
			sp.mu.Lock()
			confirmed := sp.routerConfirmedLoginPane
			sp.mu.Unlock()
			want := ""
			if change == "unchanged" {
				want = pane
			}
			if confirmed != want {
				t.Fatalf("confirmation = %q, want %q", confirmed, want)
			}
		})
	}
}
