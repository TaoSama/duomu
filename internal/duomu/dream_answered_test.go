package duomu

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

type dreamRoundTripFunc func(*http.Request) (*http.Response, error)

func (f dreamRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func waitRouterLaunchDone(t *testing.T, sp *Super) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		busy := sp.routerLaunching
		sp.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("router launch goroutine did not finish before test teardown")
}

func TestDriveDreamWaitsWhenRemoteMachineUnanswered(t *testing.T) {
	hub, mac := newFakeHerdr(t), newFakeHerdr(t)
	sp := newRouterTestSuper(t, hub)
	h := sp.s.herdr
	h.mu.Lock()
	h.remote["mac"] = &Machine{ID: "mac", Name: "mac", Online: true, conn: &herdrConn{dial: mac.dial}}
	h.mu.Unlock()
	mac.add("w21", dreamLabel, dreamName, "claude", "/router")

	prev := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	sp.setLastDream(prev)
	d := &dreamRun{at: time.Now().Add(-3 * time.Minute), machine: "mac", started: true, worked: true}
	sp.mu.Lock()
	sp.dream = d
	sp.mu.Unlock()

	// Remote machine "mac" did not answer this tick (only hub "" answered).
	sp.checkDream(t.Context(), map[string]liveAgent{}, map[string]bool{"": true}, false)

	sp.mu.Lock()
	stillDreaming := sp.dream == d
	sp.mu.Unlock()
	if !stillDreaming {
		t.Fatal("dream finished prematurely when remote machine missed a single list")
	}
	if !sp.lastDream().Equal(prev) {
		t.Fatalf("lastDream advanced to %v, want %v", sp.lastDream(), prev)
	}
	mac.mu.Lock()
	_, wsAlive := mac.ws["w21"]
	mac.mu.Unlock()
	if !wsAlive {
		t.Fatal("remote dream workspace was closed while its machine was unanswered")
	}
}

func TestDriveDreamTimeoutDoesNotMarkSuccessOrAdvanceCursor(t *testing.T) {
	for _, tc := range []struct {
		name     string
		answered map[string]bool
		live     map[string]liveAgent
	}{
		{
			name:     "answered_still_working_past_25m",
			answered: map[string]bool{"": true},
			live:     map[string]liveAgent{dreamName: {Pane: "w1:p1", Status: "working"}},
		},
		{
			name:     "unanswered_past_25m",
			answered: map[string]bool{},
			live:     map[string]liveAgent{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			f.add("w1", dreamLabel, dreamName, "claude", sp.routerDir())

			prev := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
			sp.setLastDream(prev)
			d := &dreamRun{at: time.Now().Add(-26 * time.Minute), machine: "", started: true, worked: true}
			sp.mu.Lock()
			sp.dream = d
			sp.mu.Unlock()

			sp.checkDream(t.Context(), tc.live, tc.answered, false)
			waitRouterLaunchDone(t, sp)

			sp.mu.Lock()
			dreamCleared := sp.dream == nil
			failRecorded := !sp.dreamFailAt.IsZero()
			sp.mu.Unlock()
			if !dreamCleared || !failRecorded {
				t.Fatalf("timeout did not fail cleanly: dreamCleared=%v failRecorded=%v", dreamCleared, failRecorded)
			}
			if !sp.lastDream().Equal(prev) {
				t.Fatalf("lastDream advanced on 25m timeout: got %v, want %v", sp.lastDream(), prev)
			}
			if ev := chatEvents(sp); !strings.Contains(ev, "这次整理记忆没有完成") {
				t.Fatalf("expected failure event on dream timeout, got:\n%s", ev)
			}
		})
	}
}

func TestFinishDreamSyncFailureDoesNotAdvanceCursor(t *testing.T) {
	hub, mac := newFakeHerdr(t), newFakeHerdr(t)
	sp := newRouterTestSuper(t, hub)
	failClient := &http.Client{
		Transport: dreamRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("simulated remote router sync failure")
		}),
	}

	h := sp.s.herdr
	h.mu.Lock()
	h.remote["mac"] = &Machine{
		ID: "mac", Name: "mac", Online: true,
		conn:   &herdrConn{dial: mac.dial},
		client: failClient,
	}
	h.mu.Unlock()
	sp.setRouterOn("mac", "")

	prev := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	sp.setLastDream(prev)
	d := &dreamRun{at: time.Now().Add(-2 * time.Minute), machine: "mac", started: true, worked: true}
	sp.mu.Lock()
	sp.dream = d
	sp.mu.Unlock()

	// Remote machine answered and dream exited after working, but syncRouter fails.
	sp.checkDream(t.Context(), map[string]liveAgent{}, map[string]bool{"": true, "mac": true}, false)
	waitRouterLaunchDone(t, sp)

	sp.mu.Lock()
	dreamCleared := sp.dream == nil
	failRecorded := !sp.dreamFailAt.IsZero()
	sp.mu.Unlock()
	if !dreamCleared || !failRecorded {
		t.Fatalf("sync failure did not record dream failure: dreamCleared=%v failRecorded=%v", dreamCleared, failRecorded)
	}
	if !sp.lastDream().Equal(prev) {
		t.Fatalf("lastDream advanced despite syncRouter failure: got %v, want %v", sp.lastDream(), prev)
	}
	if ev := chatEvents(sp); !strings.Contains(ev, "这次整理记忆没有完成") {
		t.Fatalf("expected failure notice when syncRouter fails, got:\n%s", ev)
	}
}

func TestCheckDreamSkipsNightlyStartWhenMachineUnanswered(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	now := time.Now()
	sp.mu.Lock()
	sp.st.Settings.DreamAt = now.Add(-10 * time.Minute).Format("15:04")
	sp.st.Settings.RouterMachine = "mac"
	sp.addEntryLocked("user", mainThread, "hello", "", "")
	sp.mu.Unlock()
	sp.setRouterOn("mac", "")

	sp.checkDream(t.Context(), map[string]liveAgent{}, map[string]bool{"": true}, false)

	if sp.dreaming() {
		t.Fatal("started nightly dream while router machine did not answer")
	}
	if !sp.lastDream().IsZero() {
		t.Fatalf("lastDream changed when machine unanswered: %v", sp.lastDream())
	}
}
