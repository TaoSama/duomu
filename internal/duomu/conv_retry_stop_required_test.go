package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func liveConvWorkersCount(sp *Super, key string, owner bool) int {
	n := 0
	for _, w := range sp.st.Workers {
		if w != nil && w.Conv == key && w.OwnerSession == owner && !w.Ended && !w.Stopped {
			n++
		}
	}
	return n
}

func waitConvStartClear(h *extHost, key string) {
	for i := 0; i < 200; i++ {
		if _, ok := h.starting.Load(key); !ok {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// TestConvRetryStopFailureBlocksRequeueAndPreservesOldSession covers:
// manual retry, auto-fallback, and hard quota when stopping the old session
// fails (e.g. worker_pane_in_use / pane close failure). None of them may
// requeue or spawn a second worker, and the old session association must stay.
func TestConvRetryStopFailureBlocksRequeueAndPreservesOldSession(t *testing.T) {
	t.Run("manual retry fails with 409 and preserves old session", func(t *testing.T) {
		s, f, pane := chatServer(t, 0, "codex")
		sp, h, srv := newConvRetryTestEnvWithHerdr(t, s.herdr)
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_stop_fail_manual", larkOwner)
		h.store.update(c.ID, func(x *InboxConv) {
			x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = "worker-live" })
		})
		f.mu.Lock()
		f.panes[pane].status = "working"
		f.mu.Unlock()

		sp.mu.Lock()
		r.Status = "delivered"
		r.WaitForConvWorker = false
		old := &Worker{
			Name: "worker-live", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: pane, Session: "retained", Status: "working", ConvTrigger: r.ID,
			RuntimeError: true, LastError: "HTTP 503", LastFailedTrigger: r.ID,
			CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		rec := httptest.NewRecorder()
		body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default","worker":"worker-live"}`, r.ID)
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		if rec.Code != http.StatusConflict {
			t.Fatalf("status=%d body=%s, want 409", rec.Code, rec.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp["code"] != convRetryOldSessionRunningCode {
			t.Fatalf("code=%v, want %q", resp["code"], convRetryOldSessionRunningCode)
		}
		if resp["error"] != convRetryOldSessionRunningMsg {
			t.Fatalf("error=%v, want %q", resp["error"], convRetryOldSessionRunningMsg)
		}
		if resp["worker"] != "worker-live" || resp["pane_id"] != pane {
			t.Fatalf("response missing old session link: worker=%v pane_id=%v", resp["worker"], resp["pane_id"])
		}

		sp.mu.Lock()
		if r.Status == "queued" || r.WaitForConvWorker || r.ConvChannel != nil {
			sp.mu.Unlock()
			t.Fatalf("failed stop must NOT requeue trigger: status=%s wait=%v ch=%+v", r.Status, r.WaitForConvWorker, r.ConvChannel)
		}
		if old.Ended || old.Stopped || old.BotAgentRetiring || old.ConvTrigger != r.ID || old.PaneID != pane {
			sp.mu.Unlock()
			t.Fatalf("failed stop must preserve old worker association: %+v", old)
		}
		curConv, _ := h.store.conv(c.ID)
		if curConv.askOf("").OwnerWorker != "worker-live" {
			sp.mu.Unlock()
			t.Fatalf("OwnerWorker lost: got %q", curConv.askOf("").OwnerWorker)
		}
		if live := liveConvWorkersCount(sp, c.ID, true); live != 1 {
			sp.mu.Unlock()
			t.Fatalf("expected exactly 1 live worker, got %d", live)
		}
		sp.mu.Unlock()
	})

	t.Run("auto fallback stops old session first and blocks when stop fails", func(t *testing.T) {
		s, f, pane := chatServer(t, 0, "codex")
		sp, h, _ := newConvRetryTestEnvWithHerdr(t, s.herdr)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }
		seedDispatchFailover(sp, []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc1"},
		})
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_stop_fail_auto", larkOwner)
		f.mu.Lock()
		f.panes[pane].status = "working"
		f.mu.Unlock()

		sp.mu.Lock()
		r.Status = "delivered"
		old := &Worker{
			Name: "worker-auto", Kind: "codex", Alias: strPtr("cx"), Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: pane, Session: "retained", Status: "working", ConvTrigger: r.ID,
			CreatedAt: now.Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		sp.mu.Unlock()

		switched, stopBlocked := sp.tryAutoFallbackConvWithStop(context.Background(), old, r, "API Error: 429 quota exceeded")
		if switched || !stopBlocked {
			t.Fatalf("expected switched=false stopBlocked=true, got switched=%v stopBlocked=%v", switched, stopBlocked)
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if r.Status == "queued" || r.ConvChannel != nil {
			t.Fatalf("auto fallback must NOT requeue when stop fails: status=%s ch=%+v", r.Status, r.ConvChannel)
		}
		if old.Ended || old.Stopped || old.BotAgentRetiring || old.ConvTrigger != r.ID {
			t.Fatalf("old worker association must be preserved: %+v", old)
		}
		if !sp.dispatchTargetCoolingLocked(workerTargetRef(old), now) {
			t.Fatal("quota cooldown should still be recorded when stop blocks fallback")
		}
		if len(sp.st.Entries) == 0 || !strings.Contains(sp.st.Entries[len(sp.st.Entries)-1].Text, convRetryOldSessionRunningMsg) {
			t.Fatalf("expected old-session-running notice, got %+v", sp.st.Entries)
		}
	})

	t.Run("hard quota closes pane first and blocks fallback when close fails", func(t *testing.T) {
		f := newFakeHerdr(t)
		f.closeError = &HerdrError{Code: "pane_busy", Message: "failed to close"}
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial
		sp, h, _ := newConvRetryTestEnvWithHerdr(t, hrd)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }
		seedDispatchFailover(sp, []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc1"},
		})
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_stop_fail_hq", larkOwner)
		pane := f.add("ws-hq", "label", "worker-hq", "codex", t.TempDir())

		sp.mu.Lock()
		r.Status = "delivered"
		old := &Worker{
			Name: "worker-hq", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: pane, WorkspaceID: "ws-hq", Status: "working", ConvTrigger: r.ID,
			CreatedAt: now.Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		sp.mu.Unlock()

		sp.failWorkerHardQuota(context.Background(), old, "API Error: 429 quota exceeded")

		sp.mu.Lock()
		defer sp.mu.Unlock()
		if r.Status == "queued" || r.ConvChannel != nil {
			t.Fatalf("hard quota must NOT requeue when pane close fails: status=%s ch=%+v", r.Status, r.ConvChannel)
		}
		if old.Ended || old.Stopped || old.PaneID != pane || old.LastFailedTrigger != r.ID {
			t.Fatalf("old worker must stay alive & linked when hard-quota close fails: %+v", old)
		}
		if len(sp.st.Entries) == 0 || !strings.Contains(sp.st.Entries[len(sp.st.Entries)-1].Text, convRetryOldSessionRunningMsg) {
			t.Fatalf("expected old-session-running notice, got %+v", sp.st.Entries)
		}
	})
}

// TestConvRetryStopTimeoutBlocksRequeueAndPreservesOldSession covers stop timeout
// on both manual retry and auto-fallback.
func TestConvRetryStopTimeoutBlocksRequeueAndPreservesOldSession(t *testing.T) {
	origTimeout := convRetryStopTimeout
	convRetryStopTimeout = 120 * time.Millisecond
	t.Cleanup(func() { convRetryStopTimeout = origTimeout })

	blockCh := make(chan struct{})
	t.Cleanup(func() { close(blockCh) })

	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online = true
	hrd.local.Agents = []string{"claude", "codex"}
	hrd.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-blockCh:
			return nil, context.Canceled
		}
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	c, r := seedDedicatedLarkConv(t, sp, h, "oc_stop_timeout", larkOwner)

	sp.mu.Lock()
	r.Status = "delivered"
	old := &Worker{
		Name: "worker-timeout", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
		PaneID: "w1:p1", WorkspaceID: "w1", Status: "idle", ConvTrigger: r.ID,
		RuntimeError: true, LastFailedTrigger: r.ID, CreatedAt: time.Now().Add(-time.Minute),
	}
	sp.st.Workers[old.Name] = old
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default","worker":"worker-timeout"}`, r.ID)
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), convRetryOldSessionRunningCode) {
		t.Fatalf("timeout manual retry: status=%d body=%s, want 409 %s", rec.Code, rec.Body.String(), convRetryOldSessionRunningCode)
	}

	switched, stopBlocked := sp.tryAutoFallbackConvWithStop(context.Background(), old, r, "API Error: 429 quota exceeded")
	if switched || !stopBlocked {
		t.Fatalf("timeout auto fallback: switched=%v stopBlocked=%v, want false/true", switched, stopBlocked)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if r.Status == "queued" || r.ConvChannel != nil || old.Ended || old.Stopped || old.BotAgentRetiring {
		t.Fatalf("timeout must preserve old worker and not requeue: trig=%+v old=%+v", r, old)
	}
}

// TestConvRetryOfflineMachineTreatedAsNotStopped verifies that when the old
// worker's computer is offline, manual retry, auto-fallback, hard quota, and
// offline routing all treat the old session as NOT stopped.
func TestConvRetryOfflineMachineTreatedAsNotStopped(t *testing.T) {
	hrd := &Herdr{
		local:  &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{},
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Machine: ""},
	})
	c, r := seedDedicatedLarkConv(t, sp, h, "oc_offline_old", larkOwner)

	sp.mu.Lock()
	r.Status = "delivered"
	old := &Worker{
		Name: "worker-off", Kind: "codex", Machine: "node-offline", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
		PaneID: "w1:p1@node-offline", WorkspaceID: "w1@node-offline", Status: "idle", ConvTrigger: r.ID,
		RuntimeError: true, LastFailedTrigger: r.ID, CreatedAt: now.Add(-time.Minute),
	}
	sp.st.Workers[old.Name] = old
	h.store.update(c.ID, func(x *InboxConv) {
		x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = old.Name })
	})
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// 1. Manual retry -> 409 old_session_still_running.
	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"d1","worker":"worker-off"}`, r.ID)
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), convRetryOldSessionRunningCode) {
		t.Fatalf("offline manual retry: status=%d body=%s, want 409 %s", rec.Code, rec.Body.String(), convRetryOldSessionRunningCode)
	}

	// 2. Auto fallback -> blocked, no requeue.
	switched, stopBlocked := sp.tryAutoFallbackConvWithStop(context.Background(), old, r, "API Error: 429 quota exceeded")
	if switched || !stopBlocked {
		t.Fatalf("offline auto fallback: switched=%v stopBlocked=%v, want false/true", switched, stopBlocked)
	}

	// 3. Hard quota -> blocked, old worker stays alive, no requeue.
	sp.failWorkerHardQuota(context.Background(), old, "API Error: 429 quota exceeded")

	// 4. Offline route failover must NOT retire a live-pane offline worker.
	sp.mu.Lock()
	retired := sp.retireOfflineConvWorkerForFailoverLocked(old, c, r, larkBotRoute{})
	sp.mu.Unlock()
	if retired {
		t.Fatal("retireOfflineConvWorkerForFailoverLocked must NOT retire offline worker with live pane/turn")
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if r.Status == "queued" || r.ConvChannel != nil || old.Ended || old.Stopped || old.BotAgentRetiring {
		t.Fatalf("offline machine must keep old worker live and never requeue: trig=%+v old=%+v", r, old)
	}
}

// TestConvRetryAfterOldSessionStoppedCreatesOnlyOneSession verifies that once
// the old session actually stops, retrying succeeds and spawns exactly ONE new
// session (no duplicate live workers).
func TestConvRetryAfterOldSessionStoppedCreatesOnlyOneSession(t *testing.T) {
	f := newFakeHerdr(t)
	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online = true
	hrd.local.Agents = []string{"claude", "codex"}
	hrd.local.conn.dial = f.dial
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	c, r := seedDedicatedLarkConv(t, sp, h, "oc_stop_then_retry", larkOwner)

	pane := f.add("ws-old", "label", "worker-old", "codex", t.TempDir())
	f.mu.Lock()
	f.panes[pane].status = "idle"
	f.panes[pane].screen = workerIdleScreen("codex")
	f.mu.Unlock()

	sp.mu.Lock()
	r.Status = "delivered"
	r.WaitForConvWorker = false
	old := &Worker{
		Name: "worker-old", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
		PaneID: pane, WorkspaceID: "ws-old", Status: "idle", ConvTrigger: r.ID,
		RuntimeError: true, LastFailedTrigger: r.ID, CreatedAt: time.Now().Add(-time.Minute),
	}
	sp.st.Workers[old.Name] = old
	h.store.update(c.ID, func(x *InboxConv) {
		x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = old.Name })
	})
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Retry stops the idle old worker cleanly, requeues, and spawns ONE new worker.
	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default","worker":"worker-old"}`, r.ID)
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 after clean stop, got %d %s", rec.Code, rec.Body.String())
	}

	sp.mu.Lock()
	if !old.Ended || !old.Stopped || old.PaneID != "" {
		sp.mu.Unlock()
		t.Fatalf("old worker must be confirmed stopped before 202: %+v", old)
	}
	sp.routeExtensionLocked(r, map[string]liveAgent{}, nil, false)
	sp.mu.Unlock()
	waitConvStartClear(h, c.ID)

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if live := liveConvWorkersCount(sp, c.ID, true); live != 1 {
		t.Fatalf("expected exactly 1 live worker after retry, got %d", live)
	}
}

// TestConvRetryDoubleClickConcurrentAndSequential verifies double-clicking
// retry both concurrently (while stop is in flight) and sequentially (after
// stop fails) never requeues or creates duplicate sessions.
func TestConvRetryDoubleClickConcurrentAndSequential(t *testing.T) {
	t.Run("concurrent double-click while stop is in flight", func(t *testing.T) {
		f := newFakeHerdr(t)
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}

		enterStop := make(chan struct{})
		releaseStop := make(chan struct{})
		var once sync.Once
		hrd.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
			once.Do(func() {
				close(enterStop)
				<-releaseStop
			})
			return f.dial(ctx)
		}
		sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_double_click_conc", larkOwner)
		pane := f.add("ws-dc", "label", "worker-dc", "codex", t.TempDir())
		f.mu.Lock()
		f.panes[pane].status = "working"
		f.mu.Unlock()

		sp.mu.Lock()
		r.Status = "delivered"
		old := &Worker{
			Name: "worker-dc", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: pane, WorkspaceID: "ws-dc", Status: "working", ConvTrigger: r.ID,
			RuntimeError: true, LastFailedTrigger: r.ID, CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default","worker":"worker-dc"}`, r.ID)
		rec1 := httptest.NewRecorder()
		done1 := make(chan struct{})
		go func() {
			defer close(done1)
			srv.superConvRetryChannel(rec1, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		}()

		<-enterStop
		rec2 := httptest.NewRecorder()
		srv.superConvRetryChannel(rec2, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		close(releaseStop)
		<-done1

		if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), "正在换通道重试中") {
			t.Fatalf("second concurrent click: status=%d body=%s, want 409 in-flight", rec2.Code, rec2.Body.String())
		}
		if rec1.Code != http.StatusConflict || !strings.Contains(rec1.Body.String(), convRetryOldSessionRunningCode) {
			t.Fatalf("first click after failed stop: status=%d body=%s, want 409 %s", rec1.Code, rec1.Body.String(), convRetryOldSessionRunningCode)
		}
	})

	t.Run("sequential double-click after failed stop both fail cleanly", func(t *testing.T) {
		s, f, pane := chatServer(t, 0, "codex")
		sp, h, srv := newConvRetryTestEnvWithHerdr(t, s.herdr)
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_double_click_seq", larkOwner)
		f.mu.Lock()
		f.panes[pane].status = "working"
		f.mu.Unlock()

		sp.mu.Lock()
		r.Status = "delivered"
		old := &Worker{
			Name: "worker-seq", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: pane, Session: "retained", Status: "working", ConvTrigger: r.ID,
			RuntimeError: true, LastFailedTrigger: r.ID, CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default","worker":"worker-seq"}`, r.ID)
		for i := 1; i <= 2; i++ {
			rec := httptest.NewRecorder()
			srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader([]byte(body))))
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), convRetryOldSessionRunningCode) {
				t.Fatalf("click %d: status=%d body=%s, want 409 %s", i, rec.Code, rec.Body.String(), convRetryOldSessionRunningCode)
			}
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if r.Status == "queued" || old.Ended || old.BotAgentRetiring || liveConvWorkersCount(sp, c.ID, true) != 1 {
			t.Fatalf("sequential double click corrupted state: trig=%+v old=%+v", r, old)
		}
	})
}

// TestConvRetryAfterRestartPreservesGuardAndBlocksDuplicate verifies that after
// reloading Hub state from SQLite (including a persisted BotAgentRetiring old
// worker and queued retry trigger), neither routeExtensionLocked,
// startConvWorkerWithToken, nor superConvRetryChannel skips the live old
// worker to spawn a second session.
func TestConvRetryAfterRestartPreservesGuardAndBlocksDuplicate(t *testing.T) {
	s, f, pane := chatServer(t, 0, "codex")
	dir := t.TempDir()
	f.mu.Lock()
	f.panes[pane].status = "working"
	f.mu.Unlock()

	srv1 := &Server{herdr: s.herdr, dataDir: dir, home: t.TempDir()}
	sp1, err := newSuper(srv1, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv1.sup = sp1
	h1 := newExtHost(srv1, sp1, dir)
	srv1.ext = h1

	c, r := seedDedicatedLarkConv(t, sp1, h1, "oc_restart_guard", larkOwner)
	h1.store.update(c.ID, func(x *InboxConv) {
		x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = "worker-pre-restart" })
	})
	sp1.mu.Lock()
	r.Status = "queued"
	r.WaitForConvWorker = true
	r.ConvRetried = true
	r.ConvChannel = &convChannelTarget{Kind: "claude", Manual: true}
	old := &Worker{
		Name: "worker-pre-restart", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
		PaneID: pane, Session: "retained", Status: "working", ConvTrigger: r.ID,
		BotAgentRetiring: true, RuntimeError: true, LastFailedTrigger: r.ID,
		CreatedAt: time.Now().Add(-time.Minute),
	}
	sp1.st.Workers[old.Name] = old
	if err := sp1.flushLocked(); err != nil {
		sp1.mu.Unlock()
		t.Fatal(err)
	}
	sp1.mu.Unlock()
	_ = sp1.db.Close()
	_ = h1.store.db.Close()

	// Restart: open fresh Super + extHost from the same dataDir.
	srv2 := &Server{herdr: s.herdr, dataDir: dir, home: srv1.home}
	sp2, err := newSuper(srv2, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sp2.db.Close() })
	srv2.sup = sp2
	h2 := newExtHost(srv2, sp2, dir)
	t.Cleanup(func() { _ = h2.store.db.Close() })
	srv2.ext = h2

	c2, ok := h2.store.conv(c.ID)
	if !ok {
		t.Fatal("conv missing after restart")
	}
	sp2.mu.Lock()
	r2 := sp2.st.trigger(r.ID)
	if r2 == nil {
		sp2.mu.Unlock()
		t.Fatal("trigger missing after restart")
	}
	// 1. routeExtensionLocked must NOT skip the persisted retiring old worker!
	routed := sp2.routeExtensionLocked(r2, map[string]liveAgent{"worker-pre-restart": {}}, nil, false)
	_, starting := h2.starting.Load(c2.ID)
	sp2.mu.Unlock()
	if routed || starting {
		t.Fatalf("after restart routeExtensionLocked must not launch duplicate while retiring worker is live: routed=%v starting=%v", routed, starting)
	}

	// 2. Direct startConvWorkerWithToken must also refuse to spawn a second worker.
	h2.startConvWorker(c2, "", Worker{}, r2, larkBotRoute{})
	sp2.mu.Lock()
	if live := liveConvWorkersCount(sp2, c2.ID, true); live != 1 {
		sp2.mu.Unlock()
		t.Fatalf("startConvWorker must not spawn duplicate after restart, live=%d", live)
	}
	if r2.ConvChannel != nil || r2.WaitForConvWorker {
		sp2.mu.Unlock()
		t.Fatalf("blocked startConvWorker must clear queued retry flags: ch=%+v wait=%v", r2.ConvChannel, r2.WaitForConvWorker)
	}
	r2.Status = "delivered"
	sp2.mu.Unlock()

	// 3. Manual retry after restart must still find the retiring live old worker and block with 409!
	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default"}`, r2.ID)
	srv2.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), convRetryOldSessionRunningCode) {
		t.Fatalf("manual retry after restart: status=%d body=%s, want 409 %s", rec.Code, rec.Body.String(), convRetryOldSessionRunningCode)
	}
}
