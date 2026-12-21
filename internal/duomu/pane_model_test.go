package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSwitchCommands(t *testing.T) {
	for _, c := range []struct {
		kind     string
		from, to [2]string
		want     []string
	}{
		{"codex", [2]string{"gpt-6.1-sol", "medium"}, [2]string{"gpt-6.1-sol", "high"}, []string{"/model gpt-6.1-sol --reasoning=high"}},
		{"codex", [2]string{"gpt-6.1-sol", ""}, [2]string{"gpt-6.1-mini", ""}, []string{"/model gpt-6.1-mini"}},
		{"codex", [2]string{"gpt-6.1-sol", "high"}, [2]string{"gpt-6.1-sol", "high"}, nil},
		{"codex", [2]string{"gpt-6.1-sol", "high"}, [2]string{"", "low"}, nil}, // codex's level goes with a model
		// Both would change every new session's default.
		{"claude", [2]string{"opus", "high"}, [2]string{"sonnet", "low"}, nil},
		{"antigravity", [2]string{"gemini-4-neon", "high"}, [2]string{"gemini-4-neon", "low"}, nil},
	} {
		if got := switchCommands(c.kind, c.from, c.to); !slices.Equal(got, c.want) {
			t.Errorf("switchCommands(%q, %q, %q) = %q, want %q", c.kind, c.from, c.to, got, c.want)
		}
	}
}

// attachCodexModelEcho simulates a real Codex TUI printing a confirmation
// receipt ("• Model changed to <model> <effort> for this conversation") upon
// receiving /model, while recording regular prompts cleanly.
func attachCodexModelEcho(p *fakePane) {
	p.onPrompt = func(text string) {
		p.said = append(p.said, text)
		p.seq++
		if rest, ok := strings.CutPrefix(text, "/model "); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				model := fields[0]
				effort := ""
				for _, f := range fields[1:] {
					if v, ok := strings.CutPrefix(f, "--reasoning="); ok {
						effort = v
					}
				}
				line := "• Model changed to " + model
				if effort != "" {
					line += " " + effort
				}
				line += " for this conversation\n› \n"
				p.screen = strings.TrimSuffix(p.screen, "› \n") + line
				return
			}
		}
		p.screen = strings.TrimSuffix(p.screen, "› \n") + "› " + text + "\n› \n"
	}
}

func TestPendingModelSwitchQueueOverwriteAndApplyAtTurnBoundary(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = 15 * time.Millisecond
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "working"
	p.screen = "working...\n"
	attachCodexModelEcho(p)
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	postModel := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.SetPathValue("id", pane)
		w := httptest.NewRecorder()
		s.switchModel(w, req)
		return w
	}

	// First busy queue request.
	w1 := postModel(`{"kind":"codex","model":"gpt-5.4","effort":"medium","from":["gpt-5.3","medium"],"queue":true}`)
	if w1.Code != http.StatusOK {
		t.Fatalf("first queue status %d: %s", w1.Code, w1.Body.String())
	}
	var res1 struct {
		OK     bool `json:"ok"`
		Queued bool `json:"queued"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &res1); err != nil || !res1.OK || !res1.Queued {
		t.Fatalf("first queue body = %s", w1.Body.String())
	}

	// Overwrite before turn finishes: only the latest target should be sent.
	w2 := postModel(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"],"queue":true}`)
	if w2.Code != http.StatusOK {
		t.Fatalf("overwrite queue status %d: %s", w2.Code, w2.Body.String())
	}
	if ps := s.pendingSwitch(pane); ps == nil || ps.Model != "gpt-5.4" || ps.Effort != "high" {
		t.Fatalf("pending switch = %+v", ps)
	}

	// Blocked state must defer execution until unblocked and idle.
	f.mu.Lock()
	p.status = "blocked"
	f.mu.Unlock()
	time.Sleep(45 * time.Millisecond)
	f.mu.Lock()
	if len(p.said) != 0 {
		t.Fatalf("switch ran while blocked: %v", p.said)
	}
	p.status = "idle"
	p.screen = "› \n"
	f.mu.Unlock()
	h.listsChanged()

	waitFor(t, "queued switch applied at turn boundary", func() bool {
		return s.pendingSwitch(pane) == nil
	})

	f.mu.Lock()
	said := slices.Clone(p.said)
	f.mu.Unlock()
	if !slices.Equal(said, []string{"/model gpt-5.4 --reasoning=high"}) {
		t.Fatalf("sent commands = %v, want single final switch", said)
	}
	if run, ok := h.Run(pane); !ok || *run != [2]string{"gpt-5.4", "high"} {
		t.Fatalf("recorded run = %v (ok=%v)", run, ok)
	}
}

func TestPendingModelSwitchCancelAndSessionGone(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = 15 * time.Millisecond
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "working"
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	// Queue then cancel via DELETE endpoint.
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"],"queue":true}`))
	req.SetPathValue("id", pane)
	w := httptest.NewRecorder()
	s.switchModel(w, req)
	if w.Code != http.StatusOK || s.pendingSwitch(pane) == nil {
		t.Fatalf("queue failed: %d %s", w.Code, w.Body.String())
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/", nil)
	delReq.SetPathValue("id", pane)
	delW := httptest.NewRecorder()
	s.cancelPendingModel(delW, delReq)
	if delW.Code != http.StatusOK || s.pendingSwitch(pane) != nil {
		t.Fatalf("cancel failed: %d %s", delW.Code, delW.Body.String())
	}

	// Re-queue then remove pane (session exited): must discard without sending.
	req2 := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"],"queue":true}`))
	req2.SetPathValue("id", pane)
	w2 := httptest.NewRecorder()
	s.switchModel(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("re-queue failed: %d %s", w2.Code, w2.Body.String())
	}

	f.mu.Lock()
	delete(f.panes, pane)
	f.mu.Unlock()
	h.listsChanged()

	waitFor(t, "pending switch dropped when pane exited", func() bool {
		return s.pendingSwitch(pane) == nil
	})
}

func TestPendingModelSwitchFlushesBeforeSubmit(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = time.Hour // keep watcher idle so submitPane drives the flush
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "working"
	attachCodexModelEcho(p)
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	qReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"],"queue":true}`))
	qReq.SetPathValue("id", pane)
	qW := httptest.NewRecorder()
	s.switchModel(qW, qReq)
	if qW.Code != http.StatusOK || s.pendingSwitch(pane) == nil {
		t.Fatalf("queue failed: %d %s", qW.Code, qW.Body.String())
	}

	// Turn becomes idle right as user submits the next message.
	f.mu.Lock()
	p.status = "idle"
	p.screen = "› \n"
	f.mu.Unlock()

	subReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"text":"next turn message"}`))
	subReq.SetPathValue("id", pane)
	subW := httptest.NewRecorder()
	s.submitPane(subW, subReq)
	if subW.Code != http.StatusOK {
		t.Fatalf("submit status %d: %s", subW.Code, subW.Body.String())
	}
	if s.pendingSwitch(pane) != nil {
		t.Fatalf("pending switch still present after submit")
	}
	f.mu.Lock()
	said := slices.Clone(p.said)
	f.mu.Unlock()
	if !slices.Equal(said, []string{"/model gpt-5.4 --reasoning=high", "next turn message"}) {
		t.Fatalf("order = %v, want model switch before user message", said)
	}
}

func TestPendingModelSwitchConcurrentWatchAndSubmitNoDuplicate(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = 15 * time.Millisecond
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "working"
	p.screen = "working...\n"
	attachCodexModelEcho(p)
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	// Queue while working.
	qReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"],"queue":true}`))
	qReq.SetPathValue("id", pane)
	qW := httptest.NewRecorder()
	s.switchModel(qW, qReq)
	if qW.Code != http.StatusOK {
		t.Fatalf("queue failed: %d %s", qW.Code, qW.Body.String())
	}

	// Gate pane.read so watchPendingSwitch pauses while holding the per-pane applying barrier.
	readEntered := make(chan struct{}, 8)
	readGate := make(chan struct{})
	gateClosed := false
	closeGate := func() {
		if !gateClosed {
			gateClosed = true
			close(readGate)
		}
	}
	t.Cleanup(closeGate)

	f.mu.Lock()
	f.readEntered = readEntered
	f.readGate = readGate
	p.status = "idle"
	p.screen = "› \n"
	f.mu.Unlock()
	h.listsChanged()

	select {
	case <-readEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watcher to enter readiness read")
	}

	// Concurrently submit a human prompt while the watcher is applying.
	subDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		subReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"text":"human turn"}`))
		subReq.SetPathValue("id", pane)
		subW := httptest.NewRecorder()
		s.submitPane(subW, subReq)
		subDone <- subW
	}()

	// submitPane must wait for the in-flight watcher instead of racing ahead.
	select {
	case w := <-subDone:
		t.Fatalf("submitPane completed before in-flight switch finished: status=%d body=%s", w.Code, w.Body.String())
	case <-time.After(60 * time.Millisecond):
	}

	// Release the gate; watcher finishes /model, then submitPane sends the user message.
	closeGate()

	select {
	case subW := <-subDone:
		if subW.Code != http.StatusOK {
			t.Fatalf("submit status %d: %s", subW.Code, subW.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for submitPane to complete after switch")
	}

	waitFor(t, "pending switch cleared after concurrent watch+submit", func() bool {
		return s.pendingSwitch(pane) == nil
	})

	f.mu.Lock()
	said := slices.Clone(p.said)
	f.mu.Unlock()
	if !slices.Equal(said, []string{"/model gpt-5.4 --reasoning=high", "human turn"}) {
		t.Fatalf("said = %v, want exactly one /model followed by human turn", said)
	}
}

func TestPendingModelSwitchCancelRequeueMonotonicGen(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = 15 * time.Millisecond
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "working"
	p.screen = "working...\n"
	attachCodexModelEcho(p)
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	postModel := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.SetPathValue("id", pane)
		w := httptest.NewRecorder()
		s.switchModel(w, req)
		return w
	}
	cancelModel := func() {
		delReq := httptest.NewRequest(http.MethodDelete, "/", nil)
		delReq.SetPathValue("id", pane)
		delW := httptest.NewRecorder()
		s.cancelPendingModel(delW, delReq)
		if delW.Code != http.StatusOK {
			t.Fatalf("cancel failed: %d %s", delW.Code, delW.Body.String())
		}
	}

	// 1. Queue gen1 while working, cancel, and re-queue gen2 -> gen must be monotonic (never reset to 1).
	if w := postModel(`{"kind":"codex","model":"gpt-5.4","effort":"medium","from":["gpt-5.3","medium"],"queue":true}`); w.Code != http.StatusOK {
		t.Fatalf("first queue failed: %d %s", w.Code, w.Body.String())
	}
	s.pendingSwitches.mu.Lock()
	gen1 := s.pendingSwitches.by[pane].gen
	s.pendingSwitches.mu.Unlock()

	cancelModel()

	if w := postModel(`{"kind":"codex","model":"gpt-5.5","effort":"high","from":["gpt-5.3","medium"],"queue":true}`); w.Code != http.StatusOK {
		t.Fatalf("re-queue failed: %d %s", w.Code, w.Body.String())
	}
	s.pendingSwitches.mu.Lock()
	gen2 := s.pendingSwitches.by[pane].gen
	s.pendingSwitches.mu.Unlock()
	if gen2 <= gen1 {
		t.Fatalf("generation did not increase monotonically after cancel+requeue: gen1=%d gen2=%d", gen1, gen2)
	}
	// Late cleanup from stale gen1 must NOT delete gen2.
	if s.clearPendingSwitchIfGen(pane, gen1) {
		t.Fatal("stale gen1 cleared newer queued switch gen2")
	}
	if ps := s.pendingSwitch(pane); ps == nil || ps.Model != "gpt-5.5" || ps.Effort != "high" {
		t.Fatalf("gen2 switch corrupted after stale gen1 clear: %+v", ps)
	}

	// 2. Trap live watcher for gen2 mid-read, cancel gen2 and immediately re-queue gen3.
	readEntered := make(chan struct{}, 8)
	readGate := make(chan struct{})
	gateClosed := false
	closeGate := func() {
		if !gateClosed {
			gateClosed = true
			close(readGate)
		}
	}
	t.Cleanup(closeGate)

	f.mu.Lock()
	f.readEntered = readEntered
	f.readGate = readGate
	p.status = "idle"
	p.screen = "› \n"
	f.mu.Unlock()
	h.listsChanged()

	select {
	case <-readEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for gen2 watcher to enter read")
	}

	// Cancel gen2 and re-queue gen3 directly while gen2 watcher is mid-read (fakeHerdr holds f.mu during readGate).
	cancelModel()
	_, stop3 := s.setPendingSwitch(pane, pendingModelSwitch{
		Kind:   "codex",
		Model:  "gpt-5.6",
		Effort: "xhigh",
		From:   [2]string{"gpt-5.3", "medium"},
	})
	if stop3 != nil {
		go s.watchPendingSwitch(pane, stop3)
	}
	s.pendingSwitches.mu.Lock()
	gen3 := s.pendingSwitches.by[pane].gen
	s.pendingSwitches.mu.Unlock()
	if gen3 <= gen2 {
		t.Fatalf("gen3=%d must be > gen2=%d", gen3, gen2)
	}

	// Unblock gen2 watcher: it must NOT send gpt-5.5 and must NOT clear gen3; gen3 applies cleanly.
	closeGate()
	h.listsChanged()

	waitFor(t, "re-queued gen3 switch applied", func() bool {
		return s.pendingSwitch(pane) == nil
	})
	f.mu.Lock()
	said := slices.Clone(p.said)
	f.mu.Unlock()
	if !slices.Equal(said, []string{"/model gpt-5.6 --reasoning=xhigh"}) {
		t.Fatalf("said = %v, want only gen3 switch (cancelled gen2 must not run)", said)
	}
	if run, ok := h.Run(pane); !ok || *run != [2]string{"gpt-5.6", "xhigh"} {
		t.Fatalf("recorded run = %v (ok=%v), want [gpt-5.6 xhigh]", run, ok)
	}
}

func TestPendingModelSwitchOverwriteMidReadKeepsSoleWatcherAlive(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = 15 * time.Millisecond
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "working"
	p.screen = "working...\n"
	attachCodexModelEcho(p)
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	// 1. Queue A (gpt-5.4 / medium) while working -> starts the sole watcher.
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"medium","from":["gpt-5.3","medium"],"queue":true}`))
	req.SetPathValue("id", pane)
	w := httptest.NewRecorder()
	s.switchModel(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("queue A failed: %d %s", w.Code, w.Body.String())
	}
	s.pendingSwitches.mu.Lock()
	gen1 := s.pendingSwitches.by[pane].gen
	stop1 := s.pendingSwitches.by[pane].stop
	s.pendingSwitches.mu.Unlock()

	// 2. Trap the sole watcher mid-read when the pane turns idle.
	readEntered := make(chan struct{}, 8)
	readGate := make(chan struct{})
	gateClosed := false
	closeGate := func() {
		if !gateClosed {
			gateClosed = true
			close(readGate)
		}
	}
	t.Cleanup(closeGate)

	f.mu.Lock()
	f.readEntered = readEntered
	f.readGate = readGate
	p.status = "idle"
	p.screen = "› \n"
	f.mu.Unlock()
	h.listsChanged()

	select {
	case <-readEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sole watcher to enter read")
	}

	// 3. Overwrite in-place with B (gpt-5.5 / high) while watcher is mid-read:
	//    reuses the same entry & stopCh (startStop == nil) and bumps gen.
	_, startStop := s.setPendingSwitch(pane, pendingModelSwitch{
		Kind:   "codex",
		Model:  "gpt-5.5",
		Effort: "high",
		From:   [2]string{"gpt-5.3", "medium"},
	})
	if startStop != nil {
		t.Fatal("in-place overwrite unexpectedly spawned a second watcher")
	}
	s.pendingSwitches.mu.Lock()
	gen2 := s.pendingSwitches.by[pane].gen
	stop2 := s.pendingSwitches.by[pane].stop
	s.pendingSwitches.mu.Unlock()
	if gen2 <= gen1 || stop2 != stop1 {
		t.Fatalf("overwrite state mismatch: gen1=%d gen2=%d sameStop=%v", gen1, gen2, stop2 == stop1)
	}

	// 4. Unblock read: the sole watcher must NOT send A and must NOT exit;
	//    it must loop to pick up gen2 and apply B.
	closeGate()
	h.listsChanged()

	waitFor(t, "sole watcher applied overwritten switch B", func() bool {
		return s.pendingSwitch(pane) == nil
	})
	f.mu.Lock()
	said := slices.Clone(p.said)
	f.mu.Unlock()
	if !slices.Equal(said, []string{"/model gpt-5.5 --reasoning=high"}) {
		t.Fatalf("said = %v, want only overwritten switch B", said)
	}
	if run, ok := h.Run(pane); !ok || *run != [2]string{"gpt-5.5", "high"} {
		t.Fatalf("recorded run = %v (ok=%v), want [gpt-5.5 high]", run, ok)
	}
}

func TestSwitchModelQueueReturnsErrorOnCommAndReadFailures(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "idle"
	p.screen = "› \n"

	var dialFail atomic.Bool
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		if dialFail.Load() {
			return nil, errors.New("tunnel disconnected")
		}
		return f.dial(ctx)
	}
	s := &Server{herdr: h}
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	postQueue := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"],"queue":true}`))
		req.SetPathValue("id", pane)
		w := httptest.NewRecorder()
		s.switchModel(w, req)
		return w
	}

	// 1. Transport/dial error on agent.get: readiness returns "", err; HTTP must fail (502), NOT return 200 queued.
	dialFail.Store(true)
	readiness, err := s.paneSwitchReadiness(context.Background(), pane, "codex")
	if err == nil || readiness != "" {
		t.Fatalf("transport error readiness = (%q, %v), want (\"\", non-nil)", readiness, err)
	}
	w1 := postQueue()
	if w1.Code != http.StatusBadGateway {
		t.Fatalf("transport error switchModel status = %d, want 502: %s", w1.Code, w1.Body.String())
	}
	if s.pendingSwitch(pane) != nil {
		t.Fatalf("transport error unexpectedly queued pending switch: %+v", s.pendingSwitch(pane))
	}

	// 2. Non-notFound HerdrError on agent.get: must return error (409), NOT 200 queued.
	dialFail.Store(false)
	f.mu.Lock()
	f.agentGetError = &HerdrError{Code: "internal_error", Message: "herdr overloaded"}
	f.mu.Unlock()
	readiness, err = s.paneSwitchReadiness(context.Background(), pane, "codex")
	if err == nil || readiness != "" {
		t.Fatalf("agent.get rpc error readiness = (%q, %v), want (\"\", non-nil)", readiness, err)
	}
	w2 := postQueue()
	if w2.Code != http.StatusConflict {
		t.Fatalf("agent.get rpc error switchModel status = %d, want 409: %s", w2.Code, w2.Body.String())
	}
	if s.pendingSwitch(pane) != nil {
		t.Fatalf("agent.get rpc error unexpectedly queued pending switch: %+v", s.pendingSwitch(pane))
	}

	// 3. herdr.Read failure while agent.get reports idle: readiness must conservatively return "busy", err
	//    and switchModel must fail instead of blindly writing /model into an unreadable screen.
	f.mu.Lock()
	f.agentGetError = nil
	f.readError = &HerdrError{Code: "read_timeout", Message: "screen read timed out"}
	f.mu.Unlock()
	readiness, err = s.paneSwitchReadiness(context.Background(), pane, "codex")
	if err == nil || readiness != "busy" {
		t.Fatalf("herdr.Read error readiness = (%q, %v), want (\"busy\", non-nil)", readiness, err)
	}
	w3 := postQueue()
	if w3.Code != http.StatusConflict {
		t.Fatalf("herdr.Read error switchModel status = %d, want 409: %s", w3.Code, w3.Body.String())
	}
	if s.pendingSwitch(pane) != nil {
		t.Fatalf("herdr.Read error unexpectedly queued pending switch: %+v", s.pendingSwitch(pane))
	}
	f.mu.Lock()
	said := slices.Clone(p.said)
	f.mu.Unlock()
	if len(said) != 0 {
		t.Fatalf("herdr.Read error blindly wrote commands to pane: %v", said)
	}
}

func TestWatchPendingSwitchRetriesAfterTransientAgentAndReadErrors(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = 15 * time.Millisecond
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "working"
	p.screen = "working...\n"
	attachCodexModelEcho(p)

	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	// Queue while working.
	qReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"],"queue":true}`))
	qReq.SetPathValue("id", pane)
	qW := httptest.NewRecorder()
	s.switchModel(qW, qReq)
	if qW.Code != http.StatusOK || s.pendingSwitch(pane) == nil {
		t.Fatalf("queue failed: %d %s", qW.Code, qW.Body.String())
	}

	// Phase 1: transient agent.get error -> watcher must keep pending switch queued and not write.
	f.mu.Lock()
	f.calls = nil
	f.agentGetError = &HerdrError{Code: "internal_error", Message: "transient disconnect"}
	f.mu.Unlock()
	waitFor(t, "watcher hit transient agent.get error", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, c := range f.calls {
			if c == "agent.get" {
				n++
			}
		}
		return n >= 2
	})
	if s.pendingSwitch(pane) == nil {
		t.Fatal("watcher dropped pending switch on transient agent.get error")
	}

	// Phase 2: agent turns idle, but herdr.Read fails -> must conservatively skip without writing.
	f.mu.Lock()
	f.agentGetError = nil
	p.status = "idle"
	p.screen = "Do you trust this directory? (y/n)\n"
	f.readError = &HerdrError{Code: "read_timeout", Message: "transient read failure"}
	f.mu.Unlock()
	time.Sleep(45 * time.Millisecond)
	if s.pendingSwitch(pane) == nil {
		t.Fatal("watcher dropped pending switch on transient herdr.Read error")
	}
	f.mu.Lock()
	if len(p.said) != 0 {
		t.Fatalf("watcher blindly wrote during herdr.Read failure: %v", p.said)
	}
	// Phase 3: read recovers and screen is cleanly idle -> watcher applies switch.
	f.readError = nil
	p.screen = "› \n"
	f.mu.Unlock()
	h.listsChanged()

	waitFor(t, "watcher applied queued switch after transient errors cleared", func() bool {
		return s.pendingSwitch(pane) == nil
	})
	f.mu.Lock()
	said := slices.Clone(p.said)
	f.mu.Unlock()
	if !slices.Equal(said, []string{"/model gpt-5.4 --reasoning=high"}) {
		t.Fatalf("said = %v, want single switch after recovery", said)
	}
}

func TestFlushPendingSwitchBeforeSubmitTransientReadAndExecuteErrorLog(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = time.Hour
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "working"
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	qReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"],"queue":true}`))
	qReq.SetPathValue("id", pane)
	qW := httptest.NewRecorder()
	s.switchModel(qW, qReq)
	if qW.Code != http.StatusOK || s.pendingSwitch(pane) == nil {
		t.Fatalf("queue failed: %d %s", qW.Code, qW.Body.String())
	}

	// 1. Transient herdr.Read error during flush: must keep switch queued and not write /model.
	f.mu.Lock()
	p.status = "idle"
	p.screen = "› \n"
	f.readError = &HerdrError{Code: "read_timeout", Message: "read failed"}
	f.mu.Unlock()

	s.flushPendingSwitchBeforeSubmit(context.Background(), pane, nil)
	if s.pendingSwitch(pane) == nil {
		t.Fatal("flush cleared pending switch on transient herdr.Read error")
	}
	f.mu.Lock()
	if len(p.said) != 0 {
		t.Fatalf("flush wrote during herdr.Read error: %v", p.said)
	}
	// 2. Readiness passes, but executeModelSwitch fails with non-paneChanged/non-notFound error: must log.
	f.readError = nil
	f.promptError = &HerdrError{Code: "agent_busy", Message: "still busy"}
	f.mu.Unlock()

	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	s.flushPendingSwitchBeforeSubmit(context.Background(), pane, nil)
	if s.pendingSwitch(pane) == nil {
		t.Fatal("flush cleared pending switch on transient execute error")
	}
	if !strings.Contains(buf.String(), "flush pending model switch for "+pane) || !strings.Contains(buf.String(), "still busy") {
		t.Fatalf("expected log for execute error, got %q", buf.String())
	}
}

func TestRemoteNodeModelSwitchAndCancelInvalidateTitlesCache(t *testing.T) {
	const machine = "remote-host"
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/panes/w1:p1/model":
			if strings.Contains(r.URL.RawQuery, "fail=1") {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad model"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": true})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/panes/w1:p1/model/pending":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cancelled": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer nodeSrv.Close()

	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, nodeSrv.Listener.Addr().String())
		},
	}
	defer transport.CloseIdleConnections()

	h := newHerdr("", "test", t.TempDir())
	h.attach(&Machine{
		ID:     machine,
		Online: true,
		client: &http.Client{Transport: transport},
	})
	s := &Server{herdr: h}
	mux := http.NewServeMux()
	mux.Handle(paneModelRoute, s.routed(s.switchModel))
	mux.Handle(paneModelPendingRoute, s.routed(s.cancelPendingModel))

	updates, stopUpdates := h.listsUpdates()
	defer stopUpdates()

	primeCache := func() uint64 {
		titles.Lock()
		defer titles.Unlock()
		c := &titleCache{at: time.Now(), fetchedAt: time.Now(), invalidation: 7}
		titles.by[machine] = c
		return c.invalidation
	}
	t.Cleanup(func() {
		titles.Lock()
		delete(titles.by, machine)
		titles.Unlock()
	})
	drainUpdates := func() {
		for {
			select {
			case <-updates:
			default:
				return
			}
		}
	}

	// 1. POST /api/panes/{id}/model returning 200 clears remote machine title cache and wakes lists.
	inv1 := primeCache()
	drainUpdates()
	req1 := httptest.NewRequest(http.MethodPost, "/api/panes/w1:p1@"+machine+"/model", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","queue":true}`))
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("POST /model status %d: %s", rec1.Code, rec1.Body.String())
	}
	titles.Lock()
	c1 := titles.by[machine]
	at1, invAfter1 := c1.at, c1.invalidation
	titles.Unlock()
	if !at1.IsZero() || invAfter1 <= inv1 {
		t.Fatalf("POST /model did not invalidate remote titles cache: at=%v inv=%d (before %d)", at1, invAfter1, inv1)
	}
	select {
	case <-updates:
	case <-time.After(time.Second):
		t.Fatal("POST /model did not notify listsChanged")
	}

	// 2. DELETE /api/panes/{id}/model/pending returning 200 also clears cache and wakes lists.
	inv2 := primeCache()
	drainUpdates()
	req2 := httptest.NewRequest(http.MethodDelete, "/api/panes/w1:p1@"+machine+"/model/pending", nil)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("DELETE /model/pending status %d: %s", rec2.Code, rec2.Body.String())
	}
	titles.Lock()
	c2 := titles.by[machine]
	at2, invAfter2 := c2.at, c2.invalidation
	titles.Unlock()
	if !at2.IsZero() || invAfter2 <= inv2 {
		t.Fatalf("DELETE /model/pending did not invalidate remote titles cache: at=%v inv=%d (before %d)", at2, invAfter2, inv2)
	}
	select {
	case <-updates:
	case <-time.After(time.Second):
		t.Fatal("DELETE /model/pending did not notify listsChanged")
	}

	// 3. Non-200 response must leave cache intact and not spuriously broadcast.
	inv3 := primeCache()
	drainUpdates()
	req3 := httptest.NewRequest(http.MethodPost, "/api/panes/w1:p1@"+machine+"/model?fail=1", strings.NewReader(`{}`))
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec3.Code)
	}
	titles.Lock()
	c3 := titles.by[machine]
	at3, invAfter3 := c3.at, c3.invalidation
	titles.Unlock()
	if at3.IsZero() || invAfter3 != inv3 {
		t.Fatalf("non-200 /model unexpectedly invalidated cache: at=%v inv=%d", at3, invAfter3)
	}
}

func TestCodexQueuedSwitchKeepsSwitchedRunBeforeNextTurnAndUpdatesAfterNextTurn(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = 15 * time.Millisecond
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)

	const sessID = "019c0000-0000-7000-8000-00000000c204"
	rolloutDir := filepath.Join(codexHome, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(rolloutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(rolloutDir, "rollout-2026-12-21T10-00-00-"+sessID+".jsonl")
	turn1At := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano)
	turn1Log := fmt.Sprintf(`{"timestamp":%q,"type":"turn_context","payload":{"cwd":"/tmp","model":"gpt-5.3","effort":"medium"}}`+"\n", turn1At)
	if err := os.WriteFile(rolloutPath, []byte(turn1Log), 0o600); err != nil {
		t.Fatal(err)
	}

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/tmp")
	p := f.panes[pane]
	p.status = "working"
	p.screen = "working...\n"
	p.session = sessID
	attachCodexModelEcho(p)
	h := newHerdr("", "test", home)
	h.local.conn.dial = f.dial
	h.RememberRun(pane, "gpt-5.3", "medium")
	s := &Server{herdr: h, home: home}
	t.Cleanup(func() {
		s.clearPendingSwitch(pane)
		forgetLocalTitles()
	})

	// Prime title cache with turn 1's rollout ps.Ran = ["gpt-5.3", "medium"].
	sessions := s.localSessions(t.Context(), make(projectPaths), nil)
	if ps := sessions[pane]; ps.Ran == nil || *ps.Ran != [2]string{"gpt-5.3", "medium"} {
		t.Fatalf("primed ps.Ran = %+v, want [gpt-5.3 medium]", ps.Ran)
	}
	installTitleCacheForTest(t, "", &titleCache{at: time.Now(), m: sessions})

	// Queue switch while busy.
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"],"queue":true}`))
	req.SetPathValue("id", pane)
	rec := httptest.NewRecorder()
	s.switchModel(rec, req)
	if rec.Code != http.StatusOK || s.pendingSwitch(pane) == nil {
		t.Fatalf("queue failed: %d %s", rec.Code, rec.Body.String())
	}

	// Finish turn: watcher executes /model and clears pending switch.
	f.mu.Lock()
	p.status = "idle"
	p.screen = "› \n"
	f.mu.Unlock()
	h.listsChanged()
	waitFor(t, "codex queued switch applied", func() bool {
		return s.pendingSwitch(pane) == nil
	})

	// Refresh localSessions directly (still only turn 1's turn_context on disk) and inspect state().
	sessionsAfter := s.localSessions(t.Context(), make(projectPaths), nil)
	installTitleCacheForTest(t, "", &titleCache{at: time.Now(), m: sessionsAfter})
	st := s.state(t.Context())
	if len(st.Agents) != 1 {
		t.Fatalf("agents = %+v", st.Agents)
	}
	if st.Agents[0].PendingSwitch != nil {
		t.Fatalf("pending switch still set: %+v", st.Agents[0].PendingSwitch)
	}
	if st.Agents[0].Run == nil || *st.Agents[0].Run != [2]string{"gpt-5.4", "high"} {
		t.Fatalf("v.Run right after queued switch = %+v, want [gpt-5.4 high] (not overwritten by previous turn ps.Ran)", st.Agents[0].Run)
	}

	// Next turn actually starts and writes a newer turn_context (e.g. Codex fell back to gpt-5.3/low).
	turn2At := time.Now().Add(2 * time.Second).UTC().Format(time.RFC3339Nano)
	turn2Log := turn1Log + fmt.Sprintf(`{"timestamp":%q,"type":"turn_context","payload":{"cwd":"/tmp","model":"gpt-5.3","effort":"low"}}`+"\n", turn2At)
	if err := os.WriteFile(rolloutPath, []byte(turn2Log), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionsNext := s.localSessions(t.Context(), make(projectPaths), nil)
	installTitleCacheForTest(t, "", &titleCache{at: time.Now(), m: sessionsNext})
	stNext := s.state(t.Context())
	if stNext.Agents[0].Run == nil || *stNext.Agents[0].Run != [2]string{"gpt-5.3", "low"} {
		t.Fatalf("v.Run after newer turn_context = %+v, want [gpt-5.3 low]", stNext.Agents[0].Run)
	}
}

func TestRemoteCodexNodeSwitchOverridesHubLaunchRunAndStaleRan(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	const sessID = "019c0000-0000-7000-8000-00000000c205"
	rolloutDir := filepath.Join(codexHome, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(rolloutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(rolloutDir, "rollout-2026-12-21T10-00-00-"+sessID+".jsonl")
	turn1At := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(rolloutPath, []byte(fmt.Sprintf(`{"timestamp":%q,"type":"turn_context","payload":{"cwd":"/tmp","model":"gpt-5.3","effort":"medium"}}`+"\n", turn1At)), 0o600); err != nil {
		t.Fatal(err)
	}

	f := newFakeHerdr(t)
	pane := f.add("w1", "remote", "codex-remote", "codex", "/tmp")
	f.panes[pane].status = "idle"
	f.panes[pane].screen = "› \n"
	f.panes[pane].session = sessID
	attachCodexModelEcho(f.panes[pane])

	node := &Server{herdr: newHerdr("", "mac", home), home: home, node: true}
	node.herdr.local.conn.dial = f.dial
	hubHerdr, mc := remoteNode(t, f, node.NodeRoutes(), true)
	hub := &Server{herdr: hubHerdr, home: t.TempDir()}
	remotePane := pane + "@" + mc.ID
	// Hub originally launched the remote Codex session with gpt-5.3/medium.
	hub.herdr.RememberRun(remotePane, "gpt-5.3", "medium")
	t.Cleanup(func() {
		forgetLocalTitles()
		forgetMachineTitles(mc.ID)
	})

	// Node executes an explicit in-session model switch to gpt-5.4/high.
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"]}`))
	req.SetPathValue("id", pane)
	rec := httptest.NewRecorder()
	node.switchModel(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("node switchModel status %d: %s", rec.Code, rec.Body.String())
	}

	// Prime node's local title cache so /api/titles serves the post-switch snapshot,
	// then let hub fetch remote titles and compute state().
	nodeSessions := node.localSessions(t.Context(), make(projectPaths), nil)
	installTitleCacheForTest(t, "", &titleCache{at: time.Now(), m: nodeSessions})
	installTitleCacheForTest(t, mc.ID, &titleCache{})
	waitFor(t, "hub fetches remote node titles", func() bool {
		m, ver := hub.titlesForVersion(mc.ID, t.Context())
		return ver > 0 && m[pane].Run != nil
	})
	st := hub.state(t.Context())
	if len(st.Agents) != 1 {
		t.Fatalf("agents = %+v", st.Agents)
	}
	if st.Agents[0].Run == nil || *st.Agents[0].Run != [2]string{"gpt-5.4", "high"} {
		t.Fatalf("remote codex v.Run = %+v, want [gpt-5.4 high]", st.Agents[0].Run)
	}
}

func TestClaudeEffortSwitchPreservesTranscriptModel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := "/tmp/claude-p15"
	const sessID = "claude-p15-sess"
	projDir := filepath.Join(home, ".claude", "projects", "-tmp-claude-p15")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t1 := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano)
	logLine := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"requestedModel":"transcript-model","effort":"medium","message":{"model":"transcript-model","usage":{"input_tokens":10,"output_tokens":5}}}`+"\n", t1)
	if err := os.WriteFile(filepath.Join(projDir, sessID+".jsonl"), []byte(logLine), 0o600); err != nil {
		t.Fatal(err)
	}

	f := newFakeHerdr(t)
	pane := f.add("w1", "claude", "claude-1", "claude", cwd)
	p := f.panes[pane]
	p.status = "idle"
	p.session = sessID
	p.screen = claudeEffortTestPrompt
	p.onPrompt = func(text string) {
		p.said = append(p.said, text)
		if text == "/effort" {
			p.screen = claudeEffortTestPicker + "  " + claudeEffortHint + "\n"
		}
	}
	p.onKeys = func(keys []string) {
		p.sentKeys = append(p.sentKeys, keys...)
		if slices.Contains(keys, "right") {
			p.screen = strings.Replace(claudeEffortTestPicker, "──────────▲───────────────────────────────", "─────────────────────▲────────────────────", 1) + "  " + claudeEffortHint + "\n"
		}
		if slices.Contains(keys, "s") {
			p.screen = claudeEffortTestSaved + claudeEffortTestPrompt
		}
	}

	h := newHerdr("", "test", home)
	h.local.conn.dial = f.dial
	// Originally launched with launch-model/medium, then user switched model inside Claude terminal to transcript-model.
	h.RememberRun(pane, "launch-model", "medium")
	s := &Server{herdr: h, home: home}
	t.Cleanup(func() { forgetLocalTitles() })

	// Before effort switch, state() must show [transcript-model, medium].
	beforeSessions := s.localSessions(t.Context(), make(projectPaths), nil)
	installTitleCacheForTest(t, "", &titleCache{at: time.Now(), m: beforeSessions})
	stBefore := s.state(t.Context())
	if len(stBefore.Agents) != 1 || stBefore.Agents[0].Run == nil || *stBefore.Agents[0].Run != [2]string{"transcript-model", "medium"} {
		t.Fatalf("before effort switch v.Run = %+v, want [transcript-model medium]", stBefore.Agents[0].Run)
	}

	// Switch ONLY effort in Duomu to high.
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"claude","model":"transcript-model","effort":"high","from":["transcript-model","medium"]}`))
	req.SetPathValue("id", pane)
	rec := httptest.NewRecorder()
	s.switchModel(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("claude effort switch status %d: %s", rec.Code, rec.Body.String())
	}

	afterSessions := s.localSessions(t.Context(), make(projectPaths), nil)
	installTitleCacheForTest(t, "", &titleCache{at: time.Now(), m: afterSessions})
	stAfter := s.state(t.Context())
	if len(stAfter.Agents) != 1 || stAfter.Agents[0].Run == nil || *stAfter.Agents[0].Run != [2]string{"transcript-model", "high"} {
		t.Fatalf("P1-5: Claude effort switch regressed model: got %+v, want [transcript-model high]", stAfter.Agents[0].Run)
	}
}

func TestCodexModelSwitchRequiresReceiptAndRevertsOnRejectOrUnconfirmed(t *testing.T) {
	prevWait, prevPoll := codexModelConfirmWait, codexModelPollInterval
	codexModelConfirmWait = 180 * time.Millisecond
	codexModelPollInterval = 15 * time.Millisecond
	prevPendingPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = 15 * time.Millisecond
	t.Cleanup(func() {
		codexModelConfirmWait = prevWait
		codexModelPollInterval = prevPoll
		pendingSwitchPollInterval = prevPendingPoll
	})

	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	if err := os.MkdirAll(filepath.Join(codexHome, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Case 1: Codex CLI prints an explicit rejection ("Model 'gpt-9.9' is unavailable").
	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-p16", "codex", "/tmp")
	p := f.panes[pane]
	p.status = "idle"
	p.screen = "› \n"
	p.onPrompt = func(text string) {
		p.said = append(p.said, text)
		p.seq++
		p.screen = "• Model 'gpt-9.9' is unavailable. Use /model to see available models.\n› \n"
	}
	h := newHerdr("", "test", home)
	h.local.conn.dial = f.dial
	h.RememberRun(pane, "gpt-5.3", "medium")
	s := &Server{herdr: h, home: home}

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-9.9","effort":"high","from":["gpt-5.3","medium"]}`))
	req.SetPathValue("id", pane)
	rec := httptest.NewRecorder()
	s.switchModel(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("P1-6: rejected Codex /model returned 200 OK instead of error: %s", rec.Body.String())
	}
	if run, ok := h.Run(pane); !ok || *run != [2]string{"gpt-5.3", "medium"} {
		t.Fatalf("P1-6: rejected Codex /model overwrote Run to %+v, want old [gpt-5.3 medium]", run)
	}

	// Case 2: Codex CLI accepts input silently with NO confirmation receipt on screen.
	p.screen = "› \n"
	p.onPrompt = func(text string) {
		p.said = append(p.said, text)
		p.seq++
	}
	req2 := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"]}`))
	req2.SetPathValue("id", pane)
	rec2 := httptest.NewRecorder()
	s.switchModel(rec2, req2)
	if rec2.Code == http.StatusOK {
		t.Fatalf("P1-6: unconfirmed Codex /model returned 200 OK without receipt: %s", rec2.Body.String())
	}
	if run, ok := h.Run(pane); !ok || *run != [2]string{"gpt-5.3", "medium"} {
		t.Fatalf("P1-6: unconfirmed Codex /model overwrote Run to %+v, want old [gpt-5.3 medium]", run)
	}

	// Case 3: Codex opens an unexpected interactive picker -> must press Esc to close it, fail, and keep old Run.
	p.screen = "› \n"
	p.sentKeys = nil
	p.onPrompt = func(text string) {
		p.said = append(p.said, text)
		p.screen = "Select Model and Effort\n  gpt-5.4\nPress enter to select reasoning effort, or esc to dismiss.\n"
	}
	p.onKeys = func(keys []string) {
		p.sentKeys = append(p.sentKeys, keys...)
		if slices.Contains(keys, "esc") {
			p.screen = "› \n"
		}
	}
	req3 := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"]}`))
	req3.SetPathValue("id", pane)
	rec3 := httptest.NewRecorder()
	s.switchModel(rec3, req3)
	if rec3.Code == http.StatusOK {
		t.Fatalf("P1-6: interactive picker unexpectedly returned 200 OK: %s", rec3.Body.String())
	}
	if !slices.Contains(p.sentKeys, "esc") {
		t.Fatalf("P1-6: expected esc to close unexpected Codex picker, got keys=%v", p.sentKeys)
	}
	if run, ok := h.Run(pane); !ok || *run != [2]string{"gpt-5.3", "medium"} {
		t.Fatalf("P1-6: picker fallback overwrote Run to %+v, want [gpt-5.3 medium]", run)
	}

	// Case 4: Queued switch rejected at turn boundary -> stops immediately (single attempt),
	// clears pending switch, and preserves old Run so UI does not toast success.
	p.said = nil
	p.status = "working"
	p.screen = "working...\n"
	p.onPrompt = func(text string) {
		p.said = append(p.said, text)
		p.screen = "• Reasoning effort `xhigh` is not supported for model `gpt-5.4`. Supported reasoning efforts: low, medium, high\n› \n"
	}
	qReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"xhigh","from":["gpt-5.3","medium"],"queue":true}`))
	qReq.SetPathValue("id", pane)
	qRec := httptest.NewRecorder()
	s.switchModel(qRec, qReq)
	if qRec.Code != http.StatusOK || s.pendingSwitch(pane) == nil {
		t.Fatalf("queue failed: %d %s", qRec.Code, qRec.Body.String())
	}
	f.mu.Lock()
	p.status = "idle"
	p.screen = "› \n"
	f.mu.Unlock()
	h.listsChanged()
	waitFor(t, "rejected queued switch cleared without retry spam", func() bool {
		return s.pendingSwitch(pane) == nil
	})
	f.mu.Lock()
	attempts := len(p.said)
	f.mu.Unlock()
	if attempts != 1 {
		t.Fatalf("rejected queued switch retried %d times, want 1", attempts)
	}
	if run, ok := h.Run(pane); !ok || *run != [2]string{"gpt-5.3", "medium"} {
		t.Fatalf("rejected queued switch overwrote Run to %+v, want [gpt-5.3 medium]", run)
	}
}

func TestCodexSwitchTimestampPersistsAcrossHubRestart(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	const sessID = "019c0000-0000-7000-8000-00000000c206"
	rolloutDir := filepath.Join(codexHome, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(rolloutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	turn1At := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(filepath.Join(rolloutDir, "rollout-2026-12-21T10-00-00-"+sessID+".jsonl"),
		[]byte(fmt.Sprintf(`{"timestamp":%q,"type":"turn_context","payload":{"cwd":"/tmp","model":"gpt-5.3","effort":"medium"}}`+"\n", turn1At)), 0o600); err != nil {
		t.Fatal(err)
	}

	db, err := openDB(filepath.Join(home, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-restart", "codex", "/tmp")
	f.panes[pane].status = "idle"
	f.panes[pane].screen = "› \n"
	f.panes[pane].session = sessID
	attachCodexModelEcho(f.panes[pane])

	h1 := newHerdr("", "test", home)
	h1.local.conn.dial = f.dial
	loadAgentRuns(db, h1)
	h1.RememberRun(pane, "gpt-5.3", "medium")
	s1 := &Server{herdr: h1, home: home}

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"]}`))
	req.SetPathValue("id", pane)
	rec := httptest.NewRecorder()
	s1.switchModel(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("switchModel before restart failed: %d %s", rec.Code, rec.Body.String())
	}

	// Simulate hub restart with a fresh Herdr loading from the same SQLite DB.
	h2 := newHerdr("", "test", home)
	h2.local.conn.dial = f.dial
	loadAgentRuns(db, h2)
	s2 := &Server{herdr: h2, home: home}
	t.Cleanup(func() { forgetLocalTitles() })

	sessions := s2.localSessions(t.Context(), make(projectPaths), nil)
	installTitleCacheForTest(t, "", &titleCache{at: time.Now(), m: sessions})
	st := s2.state(t.Context())
	if len(st.Agents) != 1 || st.Agents[0].Run == nil || *st.Agents[0].Run != [2]string{"gpt-5.4", "high"} {
		t.Fatalf("after hub restart v.Run = %+v, want persisted [gpt-5.4 high]", st.Agents[0].Run)
	}
}

func TestStateNeverPublishesOldRunWithClearedPendingSwitch(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-race", "codex", "/tmp")
	f.panes[pane].status = "idle"
	f.panes[pane].screen = "› \n"
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	t.Cleanup(func() {
		s.clearPendingSwitch(pane)
		forgetLocalTitles()
	})

	for i := 0; i < 60; i++ {
		h.RememberRun(pane, "gpt-5.3", "medium")
		s.setPendingSwitch(pane, pendingModelSwitch{
			Kind:   "codex",
			Model:  "gpt-5.4",
			Effort: "high",
			From:   [2]string{"gpt-5.3", "medium"},
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.RememberRunSwitch(pane, "gpt-5.4", "high")
			s.clearPendingSwitch(pane)
		}()
		st := s.state(t.Context())
		<-done
		if len(st.Agents) != 1 {
			t.Fatalf("iter %d: agents = %+v", i, st.Agents)
		}
		ag := st.Agents[0]
		if ag.PendingSwitch == nil && (ag.Run == nil || *ag.Run != [2]string{"gpt-5.4", "high"}) {
			t.Fatalf("iter %d: torn snapshot observed nil PendingSwitch with old Run %+v", i, ag.Run)
		}
	}
}

func TestAgentRunsAndSwitchesPersistAtomicallyOnSecondWriteFailure(t *testing.T) {
	home := t.TempDir()
	db, err := openDB(filepath.Join(home, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	t1 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(5 * time.Minute)
	now := t1

	h1 := newHerdr("", "test", home)
	h1.nowFn = func() time.Time { return now }
	loadAgentRuns(db, h1)

	const pane = "w1:p1"
	h1.RememberRunSwitch(pane, "model-A", "medium")

	// Install a SQLite trigger that aborts the second write (agent_run_switches)
	// so any non-transactional dual write leaves torn state (model-B + t1).
	if _, err := db.Exec(`CREATE TRIGGER fail_run_switches BEFORE UPDATE ON kv WHEN NEW.k = 'agent_run_switches' BEGIN SELECT RAISE(ABORT, 'injected switch write failure'); END;`); err != nil {
		t.Fatal(err)
	}

	now = t2
	h1.RememberRunSwitch(pane, "model-B", "high")

	// Reload into a fresh Herdr (simulating hub restart after failed second write).
	h2 := newHerdr("", "test", home)
	loadAgentRuns(db, h2)
	run, swAt, ok := h2.RunWithSwitch(pane)
	if !ok || run == nil {
		t.Fatalf("reloaded run missing after failed atomic save: ok=%v run=%v", ok, run)
	}
	if *run != [2]string{"model-A", "medium"} || !swAt[0].Equal(t1) || !swAt[1].Equal(t1) {
		t.Fatalf("R2 P1-3: torn DB state after second write failure: got run=%+v swAt=%v, want atomic rollback to [model-A medium] @ %v", *run, swAt, t1)
	}
}

func TestCodexModelSwitchRequiresExplicitEffortReceiptSupportsCatalogEffortsAndBoundsReadTimeout(t *testing.T) {
	prevWait, prevPoll := codexModelConfirmWait, codexModelPollInterval
	codexModelConfirmWait = 160 * time.Millisecond
	codexModelPollInterval = 15 * time.Millisecond
	t.Cleanup(func() {
		codexModelConfirmWait = prevWait
		codexModelPollInterval = prevPoll
	})

	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	if err := os.MkdirAll(filepath.Join(codexHome, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Subtest 1: Explicit effort requested (gpt-5.4 --reasoning=high), but Codex
	// prints ONLY "Model changed to gpt-5.4" without confirming effort.
	// Must NOT return 200 OK or overwrite known effort with high.
	t.Run("missing_effort_receipt_not_confirmed", func(t *testing.T) {
		f := newFakeHerdr(t)
		pane := f.add("w1", "codex", "codex-r2-1", "codex", "/tmp")
		p := f.panes[pane]
		p.status = "idle"
		p.screen = "› \n"
		p.onPrompt = func(text string) {
			p.said = append(p.said, text)
			p.screen = "• Model changed to gpt-5.4\n› \n"
		}
		h := newHerdr("", "test", home)
		h.local.conn.dial = f.dial
		h.RememberRun(pane, "gpt-5.3", "medium")
		s := &Server{herdr: h, home: home}

		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"codex","model":"gpt-5.4","effort":"high","from":["gpt-5.3","medium"]}`))
		req.SetPathValue("id", pane)
		rec := httptest.NewRecorder()
		s.switchModel(rec, req)
		if rec.Code == http.StatusOK {
			t.Fatalf("R2 P1-4: model-only receipt falsely confirmed high effort: %s", rec.Body.String())
		}
		if run, ok := h.Run(pane); !ok || *run != [2]string{"gpt-5.3", "medium"} {
			t.Fatalf("R2 P1-4: model-only receipt overwrote known run to %+v, want [gpt-5.3 medium]", run)
		}
	})

	// Subtest 2: Model catalog effort levels "ultra" and "persistent" are parsed
	// cleanly in Codex receipts (not treated as part of the model name).
	t.Run("catalog_efforts_ultra_and_persistent_parsed", func(t *testing.T) {
		for _, eff := range []string{"ultra", "persistent"} {
			gotModel, gotEffort, ok := parseCodexModelReceiptLine("Model changed to gpt-6.2 " + eff + " for this conversation")
			if !ok || gotModel != "gpt-6.2" || gotEffort != eff {
				t.Fatalf("parseCodexModelReceiptLine(%q) = (%q, %q, %v), want (gpt-6.2, %q, true)", eff, gotModel, gotEffort, ok, eff)
			}
		}
	})

	// Subtest 3: Slow pane.read during confirmation is bounded by codexModelConfirmWait
	// via child confirmCtx (must not block for the outer 15s/30s RPC timeout).
	t.Run("slow_read_bounded_by_confirm_ctx", func(t *testing.T) {
		f := newFakeHerdr(t)
		pane := f.add("w1", "codex", "codex-r2-3", "codex", "/tmp")
		p := f.panes[pane]
		p.status = "idle"
		p.screen = "› \n"

		gate := make(chan struct{})
		t.Cleanup(func() { close(gate) })
		p.onPrompt = func(text string) {
			p.said = append(p.said, text)
			// After prompt is submitted, make subsequent pane.read hang on gate.
			f.readGate = gate
		}
		h := newHerdr("", "test", home)
		h.local.conn.dial = f.dial
		h.RememberRun(pane, "gpt-5.3", "medium")

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		start := time.Now()
		_, _, err := h.switchCodexModel(ctx, pane, "gpt-5.4", "high")
		elapsed := time.Since(start)
		if err == nil {
			t.Fatalf("expected timeout error on hung pane.read")
		}
		if elapsed > 1200*time.Millisecond {
			t.Fatalf("R2 P1-4: hung pane.read took %v, expected bounded by codexModelConfirmWait (%v)", elapsed, codexModelConfirmWait)
		}
	})
}

func TestCodexModelSwitchEnterRetryRespectsConfirmDeadlineUnderPaneLock(t *testing.T) {
	prevWait, prevPoll := codexModelConfirmWait, codexModelPollInterval
	codexModelConfirmWait = 140 * time.Millisecond
	codexModelPollInterval = 15 * time.Millisecond
	t.Cleanup(func() {
		codexModelConfirmWait = prevWait
		codexModelPollInterval = prevPoll
	})

	for _, checked := range []bool{false, true} {
		name := "unchecked_retry_blocked_by_writer_lock"
		if checked {
			name = "checked_retry_blocked_by_writer_lock"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			codexHome := filepath.Join(home, ".codex")
			t.Setenv("HOME", home)
			t.Setenv("CODEX_HOME", codexHome)
			if err := os.MkdirAll(filepath.Join(codexHome, "sessions"), 0o755); err != nil {
				t.Fatal(err)
			}

			f := newFakeHerdr(t)
			pane := f.add("w1", "codex", "codex-r3-lock", "codex", "/tmp")
			p := f.panes[pane]
			p.status = "idle"
			p.screen = "› \n"

			h := newHerdr("", "test", home)
			h.local.conn.dial = f.dial
			h.RememberRun(pane, "gpt-5.3", "medium")
			s := &Server{herdr: h, home: home}

			holderLocked := make(chan struct{})
			holderDone := make(chan struct{})
			p.onPrompt = func(text string) {
				// Draft remains unsent in input box so mid-window Enter retry triggers.
				p.box = text
				p.screen = "› " + text + "\n"
				// Acquire exclusive pane write lock right after submit returns and hold
				// it for 530ms (far longer than the 140ms confirm window).
				go func() {
					defer close(holderDone)
					lockCtx := context.WithValue(context.Background(), paneGuardKey{}, &paneGuard{
						pane: pane,
						check: func(context.Context) error {
							close(holderLocked)
							time.Sleep(530 * time.Millisecond)
							return nil
						},
					})
					_ = h.writePane(lockCtx, pane, func() error { return nil })
				}()
			}

			ctx := t.Context()
			if checked {
				ctx = s.withPaneTarget(ctx, pane, &paneTarget{Kind: "codex"})
			}
			start := time.Now()
			_, _, err := h.switchCodexModel(ctx, pane, "gpt-5.4", "high")
			elapsed := time.Since(start)
			<-holderLocked
			<-holderDone

			var he *HerdrError
			if !errors.As(err, &he) || he.Code != "codex_model_unconfirmed" {
				t.Fatalf("expected codex_model_unconfirmed, got %v", err)
			}
			if elapsed >= 380*time.Millisecond {
				t.Fatalf("R3 P1-3: Enter retry waited %v on pane lock past %v confirm deadline", elapsed, codexModelConfirmWait)
			}
			if got := f.count("pane.send_keys"); got != 0 {
				t.Fatalf("R3 P1-3: cancelled Enter retry still sent %d pane.send_keys after lock released", got)
			}
		})
	}
}
