package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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

func TestPendingModelSwitchQueueOverwriteAndApplyAtTurnBoundary(t *testing.T) {
	prevPoll := pendingSwitchPollInterval
	pendingSwitchPollInterval = 15 * time.Millisecond
	t.Cleanup(func() { pendingSwitchPollInterval = prevPoll })

	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	p := f.panes[pane]
	p.status = "working"
	p.screen = "working...\n"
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
