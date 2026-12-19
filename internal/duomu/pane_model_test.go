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
