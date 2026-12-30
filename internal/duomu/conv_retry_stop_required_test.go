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

		proveConvTurn(sp, old, r)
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

		proveConvTurn(sp, old, r)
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

	proveConvTurn(sp, old, r)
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
	proveConvTurn(sp, old, r)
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
// the old session actually stops, retrying succeeds, spawns exactly ONE new
// session, durably binds that instance, blocks duplicate retry clicks before
// and after delivery, and delivers the original message ONCE and only once.
func TestConvRetryAfterOldSessionStoppedCreatesOnlyOneSession(t *testing.T) {
	f := newFakeHerdr(t)
	f.onCreate = func(p *fakePane) {
		p.sim = true
		p.status = "idle"
	}
	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online = true
	hrd.local.Agents = []string{"claude", "codex"}
	hrd.local.conn.dial = f.dial
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	c, r := seedDedicatedLarkConv(t, sp, h, "oc_stop_then_retry", larkOwner)
	const wantMsg = "请帮我核对今天的发布清单"

	pane := f.add("ws-old", "label", "worker-old", "codex", t.TempDir())
	f.mu.Lock()
	f.panes[pane].status = "idle"
	f.panes[pane].screen = workerIdleScreen("codex")
	f.mu.Unlock()

	sp.mu.Lock()
	r.Text = wantMsg
	r.LarkText = wantMsg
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

	// 1. Retry stops the idle old worker cleanly and returns 202.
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
	sp.mu.Unlock()

	// 2. First tick spawns the single replacement worker and durably binds it.
	sp.tick(t.Context())
	waitConvStartClear(h, c.ID)

	sp.mu.Lock()
	if live := liveConvWorkersCount(sp, c.ID, true); live != 1 {
		sp.mu.Unlock()
		t.Fatalf("expected exactly 1 live worker after retry, got %d", live)
	}
	newW := sp.convWorkerForLocked(c, "", true)
	if newW == nil || newW.PaneID == "" || !r.ConvRetryWorker.matches(newW) {
		sp.mu.Unlock()
		t.Fatalf("replacement worker must be durably bound: newW=%+v bind=%+v", newW, r.ConvRetryWorker)
	}
	newPaneID := newW.PaneID
	sp.mu.Unlock()

	// 3. Replaying the retry click after launch (before delivery) MUST return 409
	// and MUST NOT stop or replace newW.
	dupRec := httptest.NewRecorder()
	srv.superConvRetryChannel(dupRec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
	if dupRec.Code != http.StatusConflict || !strings.Contains(dupRec.Body.String(), "正在换通道重试中") {
		t.Fatalf("duplicate retry after launch: status=%d body=%s, want 409 in-progress", dupRec.Code, dupRec.Body.String())
	}

	// 4. Second tick actually delivers the original message to the new worker.
	sp.tick(t.Context())
	// 5. Third tick must NOT deliver a second time.
	sp.tick(t.Context())

	f.mu.Lock()
	newPane := f.panes[newPaneID]
	var said []string
	if newPane != nil {
		said = append([]string(nil), newPane.said...)
	}
	f.mu.Unlock()
	if len(said) != 1 || !strings.Contains(said[0], wantMsg) {
		t.Fatalf("new worker pane %s must receive original message ONCE, got %d prompts: %q", newPaneID, len(said), said)
	}

	sp.mu.Lock()
	if r.Status != "delivered" || liveConvWorkersCount(sp, c.ID, true) != 1 || newW.Ended {
		sp.mu.Unlock()
		t.Fatalf("post-delivery state mismatch: status=%s live=%d ended=%v", r.Status, liveConvWorkersCount(sp, c.ID, true), newW.Ended)
	}
	sp.mu.Unlock()

	// 6. Replaying retry click after delivery while newW is handling it (not failed)
	// MUST return 409 without stopping newW.
	postRec := httptest.NewRecorder()
	srv.superConvRetryChannel(postRec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
	if postRec.Code != http.StatusConflict {
		t.Fatalf("duplicate retry after handoff: status=%d body=%s, want 409", postRec.Code, postRec.Body.String())
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if newW.Ended || newW.Stopped || liveConvWorkersCount(sp, c.ID, true) != 1 {
		t.Fatalf("duplicate retry after handoff must leave new worker intact: %+v", newW)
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

	// 2. Direct startConvWorkerWithToken must also refuse to spawn a second worker,
	// durably mark the trigger failed, and keep WaitForConvWorker=true so the next
	// tick NEVER leaks it to ordinary Router/subscriber routing.
	h2.startConvWorker(c2, "", Worker{}, r2, larkBotRoute{})
	sp2.mu.Lock()
	if live := liveConvWorkersCount(sp2, c2.ID, true); live != 1 {
		sp2.mu.Unlock()
		t.Fatalf("startConvWorker must not spawn duplicate after restart, live=%d", live)
	}
	if r2.Status != "failed" || !r2.WaitForConvWorker || r2.ConvChannel != nil || r2.ConvRetryWorker != nil {
		sp2.mu.Unlock()
		t.Fatalf("blocked startConvWorker must mark failed and keep WaitForConvWorker=true: status=%q wait=%v ch=%+v bind=%+v",
			r2.Status, r2.WaitForConvWorker, r2.ConvChannel, r2.ConvRetryWorker)
	}
	sp2.mu.Unlock()

	// Next tick must NOT route the failed trigger to Router or any other target.
	sp2.tick(t.Context())
	sp2.mu.Lock()
	if r2.Status != "failed" || len(r2.Targets) != 0 || len(r2.Deliveries) != 0 {
		sp2.mu.Unlock()
		t.Fatalf("blocked trigger leaked to ordinary routing: status=%q targets=%v deliveries=%v",
			r2.Status, r2.Targets, r2.Deliveries)
	}
	sp2.mu.Unlock()

	// 3. Manual retry after restart must still find the retiring live old worker and block with 409!
	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default"}`, r2.ID)
	srv2.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), convRetryOldSessionRunningCode) {
		t.Fatalf("manual retry after restart: status=%d body=%s, want 409 %s", rec.Code, rec.Body.String(), convRetryOldSessionRunningCode)
	}
}

// TestConvRetryEndToEndDeliveryAllPaths proves end-to-end (not just 202/requeue)
// that the bound replacement worker actually receives the original message ONCE
// and only once across auto-fallback, hard quota, launch fallback, and Hub
// restart recovery (including restart-time duplicate-click idempotency).
func TestConvRetryEndToEndDeliveryAllPaths(t *testing.T) {
	runLaunchAndDeliverOnce := func(t *testing.T, sp *Super, h *extHost, f *fakeHerdr, convID, wantMsg string, r *Trigger) *Worker {
		t.Helper()
		sp.tick(t.Context())
		waitConvStartClear(h, convID)
		c, _ := h.store.conv(convID)
		sp.mu.Lock()
		newW := sp.convWorkerForLocked(c, "", true)
		if newW == nil || newW.PaneID == "" || !r.ConvRetryWorker.matches(newW) {
			sp.mu.Unlock()
			t.Fatalf("expected durably bound replacement worker, got w=%+v bind=%+v", newW, r.ConvRetryWorker)
		}
		newPaneID := newW.PaneID
		sp.mu.Unlock()

		sp.tick(t.Context())
		sp.tick(t.Context())

		f.mu.Lock()
		p := f.panes[newPaneID]
		var said []string
		if p != nil {
			said = append([]string(nil), p.said...)
		}
		f.mu.Unlock()
		if len(said) != 1 || !strings.Contains(said[0], wantMsg) {
			t.Fatalf("replacement pane %s must receive original message ONCE, got %d prompts: %q", newPaneID, len(said), said)
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if r.Status != "delivered" || liveConvWorkersCount(sp, convID, true) != 1 {
			t.Fatalf("post-delivery invariant violated: status=%q live=%d", r.Status, liveConvWorkersCount(sp, convID, true))
		}
		return newW
	}

	t.Run("auto fallback stops old session and delivers original message once", func(t *testing.T) {
		f := newFakeHerdr(t)
		f.onCreate = func(p *fakePane) { p.sim = true; p.status = "idle" }
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial
		sp, h, _ := newConvRetryTestEnvWithHerdr(t, hrd)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }
		seedDispatchFailover(sp, []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude"},
		})
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_e2e_auto", larkOwner)
		const wantMsg = "自动换通道后请只回答一次"
		oldPane := f.add("ws-auto-old", "label", "worker-auto-old", "codex", t.TempDir())
		f.mu.Lock()
		f.panes[oldPane].status = "idle"
		f.panes[oldPane].screen = workerIdleScreen("codex")
		f.mu.Unlock()

		sp.mu.Lock()
		r.Text, r.LarkText, r.Status = wantMsg, wantMsg, "delivered"
		old := &Worker{
			Name: "worker-auto-old", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: oldPane, WorkspaceID: "ws-auto-old", Status: "idle", ConvTrigger: r.ID,
			CreatedAt: now.Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		sp.mu.Unlock()

		proveConvTurn(sp, old, r)
		switched, stopBlocked := sp.tryAutoFallbackConvWithStop(context.Background(), old, r, "API Error: 429 quota exceeded")
		if !switched || stopBlocked {
			t.Fatalf("expected switched=true stopBlocked=false, got %v/%v", switched, stopBlocked)
		}
		newW := runLaunchAndDeliverOnce(t, sp, h, f, c.ID, wantMsg, r)
		if newW.Kind != "claude" {
			t.Fatalf("expected fallback claude worker, got %s", newW.Kind)
		}
	})

	t.Run("hard quota closes old pane and delivers original message once", func(t *testing.T) {
		f := newFakeHerdr(t)
		f.onCreate = func(p *fakePane) { p.sim = true; p.status = "idle" }
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial
		sp, h, _ := newConvRetryTestEnvWithHerdr(t, hrd)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }
		seedDispatchFailover(sp, []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude"},
		})
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_e2e_hq", larkOwner)
		const wantMsg = "额度耗尽切备用后请只回答一次"
		oldPane := f.add("ws-hq-old", "label", "worker-hq-old", "codex", t.TempDir())

		sp.mu.Lock()
		r.Text, r.LarkText, r.Status = wantMsg, wantMsg, "delivered"
		old := &Worker{
			Name: "worker-hq-old", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: oldPane, WorkspaceID: "ws-hq-old", Status: "working", ConvTrigger: r.ID,
			CreatedAt: now.Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		sp.mu.Unlock()

		proveConvTurn(sp, old, r)
		sp.failWorkerHardQuota(context.Background(), old, "API Error: 429 quota exceeded")
		newW := runLaunchAndDeliverOnce(t, sp, h, f, c.ID, wantMsg, r)
		if newW.Kind != "claude" {
			t.Fatalf("expected fallback claude worker, got %s", newW.Kind)
		}
	})

	t.Run("launch fallback requeues and delivers original message once", func(t *testing.T) {
		f := newFakeHerdr(t)
		f.onCreate = func(p *fakePane) { p.sim = true; p.status = "idle" }
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial
		sp, h, _ := newConvRetryTestEnvWithHerdr(t, hrd)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }
		sp.st.Settings.WorkerKind = "codex"
		sp.st.Settings.WorkerMachine = "node-offline"
		seedDispatchFailover(sp, []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude", Machine: ""},
		})
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_e2e_launch", larkOwner)
		const wantMsg = "启动离线换备用后请只回答一次"
		sp.mu.Lock()
		r.Text, r.LarkText = wantMsg, wantMsg
		r.Status, r.WaitForConvWorker = "queued", true
		sp.mu.Unlock()

		// Simulate primary launch failing on offline machine -> tryAutoFallbackConvLaunch.
		if !sp.tryAutoFallbackConvLaunch(c, r, routerTargetRef{Kind: "codex", Machine: "node-offline"}, "machine_offline") {
			t.Fatal("expected tryAutoFallbackConvLaunch to requeue onto online backup d1")
		}
		newW := runLaunchAndDeliverOnce(t, sp, h, f, c.ID, wantMsg, r)
		if newW.Kind != "claude" || newW.Machine != "" {
			t.Fatalf("expected local claude backup worker, got kind=%s machine=%q", newW.Kind, newW.Machine)
		}
	})

	t.Run("hub restart after launch keeps duplicate retry 409 and delivers once to bound worker", func(t *testing.T) {
		f := newFakeHerdr(t)
		f.onCreate = func(p *fakePane) { p.sim = true; p.status = "idle" }
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial

		dir := t.TempDir()
		home := t.TempDir()
		srv1 := &Server{herdr: hrd, dataDir: dir, home: home}
		sp1, err := newSuper(srv1, dir)
		if err != nil {
			t.Fatal(err)
		}
		srv1.sup = sp1
		h1 := newExtHost(srv1, sp1, dir)
		srv1.ext = h1

		c, r := seedDedicatedLarkConv(t, sp1, h1, "oc_e2e_restart", larkOwner)
		const wantMsg = "重启后只投给绑定的新会话一次"
		oldPane := f.add("ws-r-old", "label", "worker-r-old", "codex", t.TempDir())
		f.mu.Lock()
		f.panes[oldPane].status = "idle"
		f.panes[oldPane].screen = workerIdleScreen("codex")
		f.mu.Unlock()

		sp1.mu.Lock()
		r.Text, r.LarkText, r.Status, r.WaitForConvWorker = wantMsg, wantMsg, "delivered", false
		old := &Worker{
			Name: "worker-r-old", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: oldPane, WorkspaceID: "ws-r-old", Status: "idle", ConvTrigger: r.ID,
			RuntimeError: true, LastFailedTrigger: r.ID, CreatedAt: time.Now().Add(-time.Minute),
		}
		sp1.st.Workers[old.Name] = old
		h1.store.update(c.ID, func(x *InboxConv) {
			x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = old.Name })
		})
		if err := sp1.flushLocked(); err != nil {
			sp1.mu.Unlock()
			t.Fatal(err)
		}
		sp1.mu.Unlock()

		// 1. Click retry -> 202, stops old worker.
		body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default","worker":"worker-r-old"}`, r.ID)
		rec1 := httptest.NewRecorder()
		srv1.superConvRetryChannel(rec1, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		if rec1.Code != http.StatusAccepted {
			t.Fatalf("first retry: status=%d body=%s, want 202", rec1.Code, rec1.Body.String())
		}

		// 2. Tick launches the new worker and durably persists ConvRetryWorker,
		// BEFORE the delivery tick runs.
		sp1.tick(t.Context())
		waitConvStartClear(h1, c.ID)
		sp1.mu.Lock()
		boundBeforeRestart := sp1.convWorkerForLocked(c, "", true)
		if boundBeforeRestart == nil || !r.ConvRetryWorker.matches(boundBeforeRestart) {
			sp1.mu.Unlock()
			t.Fatalf("expected bound replacement before restart: w=%+v bind=%+v", boundBeforeRestart, r.ConvRetryWorker)
		}
		boundPaneID := boundBeforeRestart.PaneID
		boundInstID := boundBeforeRestart.InstanceID
		if err := sp1.flushLocked(); err != nil {
			sp1.mu.Unlock()
			t.Fatal(err)
		}
		sp1.mu.Unlock()
		_ = sp1.db.Close()
		_ = h1.store.db.Close()

		// 3. Hub restarts from the same SQLite directory.
		srv2 := &Server{herdr: hrd, dataDir: dir, home: home}
		sp2, err := newSuper(srv2, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sp2.db.Close() })
		srv2.sup = sp2
		h2 := newExtHost(srv2, sp2, dir)
		t.Cleanup(func() { _ = h2.store.db.Close() })
		srv2.ext = h2

		// 4. Replaying the same POST after Hub restart MUST return 409,
		// MUST NOT stop boundPaneID, and MUST keep live == 1!
		rec2 := httptest.NewRecorder()
		srv2.superConvRetryChannel(rec2, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), "正在换通道重试中") {
			t.Fatalf("post-restart duplicate retry: status=%d body=%s, want 409 in-progress", rec2.Code, rec2.Body.String())
		}
		sp2.mu.Lock()
		c2, _ := h2.store.conv(c.ID)
		w2 := sp2.convWorkerForLocked(c2, "", true)
		if w2 == nil || w2.InstanceID != boundInstID || w2.PaneID != boundPaneID || w2.Ended || liveConvWorkersCount(sp2, c.ID, true) != 1 {
			sp2.mu.Unlock()
			t.Fatalf("post-restart duplicate retry must keep original bound worker intact: w2=%+v wantInst=%s wantPane=%s", w2, boundInstID, boundPaneID)
		}
		sp2.mu.Unlock()

		// 5. Next ticks deliver original message to the surviving bound worker ONCE.
		sp2.tick(t.Context())
		sp2.tick(t.Context())

		f.mu.Lock()
		p := f.panes[boundPaneID]
		var said []string
		if p != nil {
			said = append([]string(nil), p.said...)
		}
		f.mu.Unlock()
		if len(said) != 1 || !strings.Contains(said[0], wantMsg) {
			t.Fatalf("after restart bound pane %s must receive original message ONCE, got %d: %q", boundPaneID, len(said), said)
		}
		sp2.mu.Lock()
		r2 := sp2.st.trigger(r.ID)
		if r2 == nil || r2.Status != "delivered" || liveConvWorkersCount(sp2, c.ID, true) != 1 {
			sp2.mu.Unlock()
			t.Fatalf("post-restart delivery state mismatch: r2=%+v live=%d", r2, liveConvWorkersCount(sp2, c.ID, true))
		}
		sp2.mu.Unlock()

		// 6. Another duplicate retry click after delivery still returns 409 without stopping w2.
		rec3 := httptest.NewRecorder()
		srv2.superConvRetryChannel(rec3, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		if rec3.Code != http.StatusConflict {
			t.Fatalf("post-restart post-delivery duplicate retry: status=%d body=%s, want 409", rec3.Code, rec3.Body.String())
		}
	})

	t.Run("unbound or different worker instance is rejected even when ConvRetryWorker is set", func(t *testing.T) {
		f := newFakeHerdr(t)
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial
		sp, h, _ := newConvRetryTestEnvWithHerdr(t, hrd)
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_e2e_unbound_guard", larkOwner)
		strayPane := f.add("ws-stray", "label", "worker-stray", "claude", t.TempDir())
		f.mu.Lock()
		f.panes[strayPane].sim = true
		f.panes[strayPane].status = "idle"
		f.mu.Unlock()

		sp.mu.Lock()
		r.Status, r.WaitForConvWorker, r.ConvRetried = "queued", true, true
		r.ConvRetryWorker = &convRetryWorkerBinding{
			Worker:     "worker-stray",
			InstanceID: "expected-instance-id",
			CreatedAt:  time.Now().Add(-2 * time.Minute),
		}
		stray := &Worker{
			Name: "worker-stray", InstanceID: "different-instance-id", Kind: "claude",
			Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: strayPane, WorkspaceID: "ws-stray", Status: "idle",
			CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[stray.Name] = stray
		routed := sp.routeExtensionLocked(r, map[string]liveAgent{"worker-stray": {Pane: strayPane}}, nil, false)
		sp.mu.Unlock()
		if routed {
			t.Fatal("routeExtensionLocked must reject worker whose InstanceID/CreatedAt does not match ConvRetryWorker")
		}
		sp.tick(t.Context())
		f.mu.Lock()
		got := len(f.panes[strayPane].said)
		f.mu.Unlock()
		if got != 0 {
			t.Fatalf("unbound worker must receive 0 prompts, got %d", got)
		}
	})
}

// TestConvRetryAutoSettleStopBlockedPreservesConvTrigger verifies the full
// workerSettled path (including its outer defer) keeps ConvTrigger and progress
// intact when auto-fallback stop fails, and does not re-settle or clear it on
// repeated ticks.
func TestConvRetryAutoSettleStopBlockedPreservesConvTrigger(t *testing.T) {
	s, f, pane := chatServer(t, 0, "codex")
	sp, h, _ := newConvRetryTestEnvWithHerdr(t, s.herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude"},
	})
	c, r := seedDedicatedLarkConv(t, sp, h, "oc_auto_settle_keep", larkOwner)

	f.mu.Lock()
	f.panes[pane].status = "working"
	f.panes[pane].screen = "API Error: 429 weekly limit reached"
	f.mu.Unlock()

	sp.mu.Lock()
	r.Status = "delivered"
	old := &Worker{
		Name: "worker-settle-hold", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
		PaneID: pane, Session: "retained", Status: "idle", ConvTrigger: r.ID,
		ConvProgressRef: "prog-ref", ConvProgressMsgID: "om_prog_1",
		CreatedAt: now.Add(-time.Minute),
	}
	sp.st.Workers[old.Name] = old
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	proveConvTurn(sp, old, r)
	sp.workerSettled(context.Background(), old, false)

	sp.mu.Lock()
	entriesAfterFirst := len(sp.st.Entries)
	if old.ConvTrigger != r.ID || old.ConvProgressMsgID != "om_prog_1" {
		sp.mu.Unlock()
		t.Fatalf("stopBlocked workerSettled must keep ConvTrigger and progress intact: trigger=%q prog=%q", old.ConvTrigger, old.ConvProgressMsgID)
	}
	if !old.RuntimeError || old.LastFailedTrigger != r.ID || old.Ended || old.Stopped || old.PaneID != pane {
		sp.mu.Unlock()
		t.Fatalf("stopBlocked workerSettled must preserve old worker association: %+v", old)
	}
	if r.Status == "queued" || r.ConvChannel != nil {
		sp.mu.Unlock()
		t.Fatalf("stopBlocked workerSettled must not requeue: status=%q ch=%+v", r.Status, r.ConvChannel)
	}
	sp.mu.Unlock()

	// A repeated workerSettled observation before the user stops old must NOT
	// clear ConvTrigger or spam a duplicate notice.
	sp.workerSettled(context.Background(), old, false)

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if old.ConvTrigger != r.ID {
		t.Fatalf("repeated workerSettled must still keep ConvTrigger=%q, got %q", r.ID, old.ConvTrigger)
	}
	if len(sp.st.Entries) != entriesAfterFirst {
		t.Fatalf("repeated workerSettled must not spam duplicate notices: before=%d after=%d", entriesAfterFirst, len(sp.st.Entries))
	}
}

// TestConvRetryHardQuotaWorkspaceOnlyRequiresStop covers P2-4: when a dedicated
// worker has WorkspaceID != "" and PaneID == "", hard-quota abort must still
// locate and close the workspace's pane(s) (both root :p1 and non-root :p2) and
// block requeue if teardown fails.
func TestConvRetryHardQuotaWorkspaceOnlyRequiresStop(t *testing.T) {
	t.Run("workspace-only root pane close failure blocks requeue", func(t *testing.T) {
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
			{ID: "d1", Enabled: true, Kind: "claude"},
		})
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_hq_ws_root_fail", larkOwner)
		rootPane := f.add("ws-hq-root", "label", "worker-ws-root", "codex", t.TempDir())

		sp.mu.Lock()
		r.Status = "delivered"
		old := &Worker{
			Name: "worker-ws-root", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: "", WorkspaceID: "ws-hq-root", Status: "working", ConvTrigger: r.ID,
			CreatedAt: now.Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		sp.mu.Unlock()

		sp.failWorkerHardQuota(context.Background(), old, "API Error: 429 quota exceeded")

		sp.mu.Lock()
		defer sp.mu.Unlock()
		if r.Status == "queued" || r.ConvChannel != nil || old.Ended || old.Stopped || old.WorkspaceID != "ws-hq-root" {
			t.Fatalf("workspace-only close failure must block requeue and keep workspace: trig=%+v old=%+v", r, old)
		}
		f.mu.Lock()
		stillExists := f.panes[rootPane] != nil
		f.mu.Unlock()
		if !stillExists {
			t.Fatal("expected root pane to still exist when close failed")
		}
	})

	t.Run("workspace-only non-root pane close failure blocks requeue", func(t *testing.T) {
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
			{ID: "d1", Enabled: true, Kind: "claude"},
		})
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_hq_ws_p2_fail", larkOwner)
		f.mu.Lock()
		f.ws["ws-hq-p2"] = "label"
		f.panes["ws-hq-p2:p2"] = &fakePane{ws: "ws-hq-p2", name: "worker-ws-p2", kind: "codex", status: "working"}
		f.mu.Unlock()

		sp.mu.Lock()
		r.Status = "delivered"
		old := &Worker{
			Name: "worker-ws-p2", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: "", WorkspaceID: "ws-hq-p2", Status: "working", ConvTrigger: r.ID,
			CreatedAt: now.Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		sp.mu.Unlock()

		sp.failWorkerHardQuota(context.Background(), old, "API Error: 429 quota exceeded")

		sp.mu.Lock()
		defer sp.mu.Unlock()
		if r.Status == "queued" || r.ConvChannel != nil || old.Ended || old.Stopped || old.WorkspaceID != "ws-hq-p2" {
			t.Fatalf("workspace-only non-root close failure must block requeue: trig=%+v old=%+v", r, old)
		}
	})

	t.Run("workspace-only clean close confirms stop (including non-root pane) and delivers fallback once", func(t *testing.T) {
		f := newFakeHerdr(t)
		f.onCreate = func(p *fakePane) { p.sim = true; p.status = "idle" }
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial
		sp, h, _ := newConvRetryTestEnvWithHerdr(t, hrd)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }
		seedDispatchFailover(sp, []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude"},
		})
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_hq_ws_ok", larkOwner)
		const wantMsg = "工作区关停后再切备用只收一次"
		// Only a non-root :p2 pane exists inside ws-hq-ok (root :p1 returns pane_not_found),
		// proving PanesListed locates and closes remaining panes in the workspace.
		f.mu.Lock()
		f.ws["ws-hq-ok"] = "label"
		f.panes["ws-hq-ok:p2"] = &fakePane{ws: "ws-hq-ok", name: "worker-ws-ok", kind: "codex", status: "working"}
		f.mu.Unlock()

		sp.mu.Lock()
		r.Text, r.LarkText, r.Status = wantMsg, wantMsg, "delivered"
		old := &Worker{
			Name: "worker-ws-ok", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: "", WorkspaceID: "ws-hq-ok", Status: "working", ConvTrigger: r.ID,
			CreatedAt: now.Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		sp.mu.Unlock()

		proveConvTurn(sp, old, r)
		sp.failWorkerHardQuota(context.Background(), old, "API Error: 429 quota exceeded")

		f.mu.Lock()
		oldGone := f.panes["ws-hq-ok:p2"] == nil
		f.mu.Unlock()
		if !oldGone {
			t.Fatal("expected workspace non-root pane :p2 to be closed via PanesListed before requeue")
		}

		sp.tick(t.Context())
		waitConvStartClear(h, c.ID)
		sp.mu.Lock()
		newW := sp.convWorkerForLocked(c, "", true)
		if newW == nil || !r.ConvRetryWorker.matches(newW) {
			sp.mu.Unlock()
			t.Fatalf("expected bound replacement worker, got w=%+v bind=%+v", newW, r.ConvRetryWorker)
		}
		newPaneID := newW.PaneID
		sp.mu.Unlock()

		sp.tick(t.Context())
		sp.tick(t.Context())
		f.mu.Lock()
		p := f.panes[newPaneID]
		var said []string
		if p != nil {
			said = append([]string(nil), p.said...)
		}
		f.mu.Unlock()
		if len(said) != 1 || !strings.Contains(said[0], wantMsg) {
			t.Fatalf("replacement pane %s must receive message ONCE, got %d: %q", newPaneID, len(said), said)
		}
	})
}
