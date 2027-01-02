package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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

// restartedSuper opens dir again as a restarted hub does. Scheduled dreams depend on
// the wall clock: one would write under dir while the test removes it.
func restartedSuper(s *Server, dir string) (*Super, error) {
	sp, err := newSuper(s, dir)
	if err == nil {
		sp.st.Settings.DreamAt = "off"
	}
	return sp, err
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
	srv1.setSuper(sp1)
	h1 := newExtHost(srv1, sp1, dir)
	srv1.setExt(h1)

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
	sp2, err := restartedSuper(srv2, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sp2.db.Close() })
	srv2.setSuper(sp2)
	h2 := newExtHost(srv2, sp2, dir)
	t.Cleanup(func() { _ = h2.store.db.Close() })
	srv2.setExt(h2)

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
		srv1.setSuper(sp1)
		h1 := newExtHost(srv1, sp1, dir)
		srv1.setExt(h1)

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
		sp2, err := restartedSuper(srv2, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sp2.db.Close() })
		srv2.setSuper(sp2)
		h2 := newExtHost(srv2, sp2, dir)
		t.Cleanup(func() { _ = h2.store.db.Close() })
		srv2.setExt(h2)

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

// TestConvRetryUpgradeFromLegacyUnboundRecord covers upgrading from an older
// release (e.g. v2026.1231.1) where a retried trigger had ConvRetried=true,
// ConvChannel=nil, and no ConvRetryWorker binding persisted in SQLite.
func TestConvRetryUpgradeFromLegacyUnboundRecord(t *testing.T) {
	t.Run("provable replacement backfills binding and delivers once after upgrade", func(t *testing.T) {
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
		srv1.setSuper(sp1)
		h1 := newExtHost(srv1, sp1, dir)
		srv1.setExt(h1)

		c, r := seedDedicatedLarkConv(t, sp1, h1, "oc_upgrade_provable", larkOwner)
		const wantMsg = "升级重启前已发起换通道重试的原问题"
		newPane := f.add("wN1", "label", "larkx-upgrade-me", "claude", t.TempDir())
		f.mu.Lock()
		f.panes[newPane].sim = true
		f.panes[newPane].status = "idle"
		f.mu.Unlock()

		// Simulate exact v2026.1231.1 post-launch pre-delivery DB state:
		// old worker stopped, fresh replacement worker spawned & recorded on conv,
		// ConvChannel cleared, ConvRetried=true, ConvRetryWorker=nil.
		sp1.mu.Lock()
		r.Text, r.LarkText = wantMsg, wantMsg
		r.Status = "queued"
		r.WaitForConvWorker = true
		r.ConvRetried = true
		r.ConvChannel = nil
		r.ConvRetryWorker = nil
		wNew := &Worker{
			Name: "larkx-upgrade-me", InstanceID: "inst-legacy-new", Kind: "claude",
			Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: newPane, WorkspaceID: "wN1", Status: "idle",
			CreatedAt: r.At.Add(2 * time.Second),
		}
		sp1.st.Workers[wNew.Name] = wNew
		h1.store.update(c.ID, func(x *InboxConv) {
			x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = wNew.Name })
		})
		if err := sp1.flushLocked(); err != nil {
			sp1.mu.Unlock()
			t.Fatal(err)
		}
		sp1.mu.Unlock()
		_ = sp1.db.Close()
		_ = h1.store.db.Close()

		// Upgrade & restart onto the new version.
		srv2 := &Server{herdr: hrd, dataDir: dir, home: home}
		sp2, err := restartedSuper(srv2, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sp2.db.Close() })
		srv2.setSuper(sp2)
		h2 := newExtHost(srv2, sp2, dir)
		t.Cleanup(func() { _ = h2.store.db.Close() })
		srv2.setExt(h2)

		// Run 3 ticks: must backfill ConvRetryWorker and deliver original message ONCE.
		sp2.tick(t.Context())
		sp2.tick(t.Context())
		sp2.tick(t.Context())

		f.mu.Lock()
		said := append([]string(nil), f.panes[newPane].said...)
		f.mu.Unlock()
		if len(said) != 1 || !strings.Contains(said[0], wantMsg) {
			t.Fatalf("upgraded hub must deliver legacy unbound retry ONCE, got %d prompts: %q", len(said), said)
		}
		sp2.mu.Lock()
		r2 := sp2.st.trigger(r.ID)
		if r2 == nil || r2.Status != "delivered" || !r2.ConvRetryWorker.matches(sp2.st.Workers[wNew.Name]) {
			sp2.mu.Unlock()
			t.Fatalf("expected delivered trigger with backfilled binding, got r2=%+v", r2)
		}
		sp2.mu.Unlock()
	})

	t.Run("unprovable live old session fails explicitly instead of stalling silently and allows retry after stop", func(t *testing.T) {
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
		srv1.setSuper(sp1)
		h1 := newExtHost(srv1, sp1, dir)
		srv1.setExt(h1)

		c, r := seedDedicatedLarkConv(t, sp1, h1, "oc_upgrade_unprovable", larkOwner)
		const wantMsg = "无法确证时转明确失败再允许重试"
		oldPane := f.add("ws-leg-old", "label", "worker-leg-old", "codex", t.TempDir())
		f.mu.Lock()
		f.panes[oldPane].sim = true
		f.panes[oldPane].status = "idle"
		f.panes[oldPane].screen = workerIdleScreen("codex")
		f.mu.Unlock()

		// Legacy queued retry record, but the live worker is an older/retiring session
		// (created before t and still BotAgentRetiring): cannot prove it's a fresh replacement.
		sp1.mu.Lock()
		r.Text, r.LarkText = wantMsg, wantMsg
		r.Status = "queued"
		r.WaitForConvWorker = true
		r.ConvRetried = true
		r.ConvChannel = nil
		r.ConvRetryWorker = nil
		old := &Worker{
			Name: "worker-leg-old", InstanceID: "inst-leg-old", Kind: "codex",
			Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: oldPane, WorkspaceID: "ws-leg-old", Status: "idle",
			ConvTrigger: r.ID, BotAgentRetiring: true, CreatedAt: r.At.Add(-time.Minute),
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
		_ = sp1.db.Close()
		_ = h1.store.db.Close()

		srv2 := &Server{herdr: hrd, dataDir: dir, home: home}
		sp2, err := restartedSuper(srv2, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sp2.db.Close() })
		srv2.setSuper(sp2)
		h2 := newExtHost(srv2, sp2, dir)
		t.Cleanup(func() { _ = h2.store.db.Close() })
		srv2.setExt(h2)

		sp2.tick(t.Context())
		sp2.tick(t.Context())

		f.mu.Lock()
		oldSaid := len(f.panes[oldPane].said)
		f.mu.Unlock()
		if oldSaid != 0 {
			t.Fatalf("unprovable legacy worker must receive 0 prompts, got %d", oldSaid)
		}

		sp2.mu.Lock()
		r2 := sp2.st.trigger(r.ID)
		if r2 == nil || r2.Status != "failed" || !r2.WaitForConvWorker || len(r2.Targets) != 0 {
			sp2.mu.Unlock()
			t.Fatalf("unprovable legacy trigger must fail explicitly (not stall queued or leak to router): %+v", r2)
		}
		hasNotice := false
		for _, e := range sp2.st.Entries {
			if e.RetryTrigger == r.ID && strings.Contains(e.Text, convRetryOldSessionRunningMsg) {
				hasNotice = true
				break
			}
		}
		sp2.mu.Unlock()
		if !hasNotice {
			t.Fatal("expected visible old-session-running notice for unprovable legacy trigger")
		}

		// User can now click manual retry (which stops the idle old session cleanly)
		// and the new replacement worker delivers ONCE.
		body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default","worker":"worker-leg-old"}`, r.ID)
		rec := httptest.NewRecorder()
		srv2.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("manual retry after explicit legacy failure: status=%d body=%s, want 202", rec.Code, rec.Body.String())
		}
		sp2.tick(t.Context())
		waitConvStartClear(h2, c.ID)
		sp2.tick(t.Context())
		sp2.tick(t.Context())

		sp2.mu.Lock()
		c2, _ := h2.store.conv(c.ID)
		newW := sp2.convWorkerForLocked(c2, "", true)
		newPane := ""
		if newW != nil {
			newPane = newW.PaneID
		}
		sp2.mu.Unlock()
		f.mu.Lock()
		var newSaid []string
		if p := f.panes[newPane]; p != nil {
			newSaid = append([]string(nil), p.said...)
		}
		f.mu.Unlock()
		if len(newSaid) != 1 || !strings.Contains(newSaid[0], wantMsg) {
			t.Fatalf("manual retry after explicit failure must deliver ONCE, got %d: %q", len(newSaid), newSaid)
		}
	})

	t.Run("already delivered legacy record never resends after upgrade", func(t *testing.T) {
		f := newFakeHerdr(t)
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
		srv1.setSuper(sp1)
		h1 := newExtHost(srv1, sp1, dir)
		srv1.setExt(h1)

		c, r := seedDedicatedLarkConv(t, sp1, h1, "oc_upgrade_delivered", larkOwner)
		pane := f.add("wN2", "label", "larkx-delivered-me", "claude", t.TempDir())
		f.mu.Lock()
		f.panes[pane].sim = true
		f.panes[pane].status = "idle"
		f.mu.Unlock()

		sp1.mu.Lock()
		r.Status = "delivered"
		r.WaitForConvWorker = true
		r.ConvRetried = true
		r.ConvChannel = nil
		r.ConvRetryWorker = nil
		w := &Worker{
			Name: "larkx-delivered-me", InstanceID: "inst-deliv", Kind: "claude",
			Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: pane, WorkspaceID: "wN2", Status: "idle",
			CreatedAt: r.At.Add(2 * time.Second),
		}
		sp1.st.Workers[w.Name] = w
		h1.store.update(c.ID, func(x *InboxConv) {
			x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = w.Name })
		})
		if err := sp1.flushLocked(); err != nil {
			sp1.mu.Unlock()
			t.Fatal(err)
		}
		sp1.mu.Unlock()
		_ = sp1.db.Close()
		_ = h1.store.db.Close()

		srv2 := &Server{herdr: hrd, dataDir: dir, home: home}
		sp2, err := restartedSuper(srv2, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sp2.db.Close() })
		srv2.setSuper(sp2)
		h2 := newExtHost(srv2, sp2, dir)
		t.Cleanup(func() { _ = h2.store.db.Close() })
		srv2.setExt(h2)

		sp2.tick(t.Context())
		sp2.tick(t.Context())
		sp2.tick(t.Context())

		f.mu.Lock()
		got := len(f.panes[pane].said)
		f.mu.Unlock()
		if got != 0 {
			t.Fatalf("already-delivered legacy record must NEVER resend, got %d prompts", got)
		}
		sp2.mu.Lock()
		defer sp2.mu.Unlock()
		if r2 := sp2.st.trigger(r.ID); r2 == nil || r2.Status != "delivered" {
			t.Fatalf("already-delivered legacy record status corrupted: %+v", r2)
		}
	})

	t.Run("already answered legacy queued record retires without resending", func(t *testing.T) {
		f := newFakeHerdr(t)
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
		srv1.setSuper(sp1)
		h1 := newExtHost(srv1, sp1, dir)
		srv1.setExt(h1)

		c, r := seedDedicatedLarkConv(t, sp1, h1, "oc_upgrade_answered", larkOwner)
		pane := f.add("wN3", "label", "larkx-answered-me", "claude", t.TempDir())
		f.mu.Lock()
		f.panes[pane].sim = true
		f.panes[pane].status = "idle"
		f.mu.Unlock()

		sp1.mu.Lock()
		r.Status = "queued"
		r.WaitForConvWorker = true
		r.ConvRetried = true
		r.ConvChannel = nil
		r.ConvRetryWorker = nil
		w := &Worker{
			Name: "larkx-answered-me", InstanceID: "inst-ans", Kind: "claude",
			Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: pane, WorkspaceID: "wN3", Status: "idle",
			CreatedAt: r.At.Add(2 * time.Second),
		}
		sp1.st.Workers[w.Name] = w
		h1.store.update(c.ID, func(x *InboxConv) {
			x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = w.Name })
		})
		if _, err := sp1.db.Exec(`INSERT INTO ext_trigger_answers(conv, trigger_id, ref, state, at) VALUES(?, ?, 'ref-1', 'sent', ?)`, c.ID, r.ID, time.Now().Unix()); err != nil {
			sp1.mu.Unlock()
			t.Fatal(err)
		}
		if err := sp1.flushLocked(); err != nil {
			sp1.mu.Unlock()
			t.Fatal(err)
		}
		sp1.mu.Unlock()
		_ = sp1.db.Close()
		_ = h1.store.db.Close()

		srv2 := &Server{herdr: hrd, dataDir: dir, home: home}
		sp2, err := restartedSuper(srv2, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sp2.db.Close() })
		srv2.setSuper(sp2)
		h2 := newExtHost(srv2, sp2, dir)
		t.Cleanup(func() { _ = h2.store.db.Close() })
		srv2.setExt(h2)

		sp2.tick(t.Context())
		sp2.tick(t.Context())

		f.mu.Lock()
		got := len(f.panes[pane].said)
		f.mu.Unlock()
		if got != 0 {
			t.Fatalf("already-answered legacy record must NEVER resend, got %d prompts", got)
		}
		sp2.mu.Lock()
		defer sp2.mu.Unlock()
		if r2 := sp2.st.trigger(r.ID); r2 == nil || r2.Status != "delivered" {
			t.Fatalf("already-answered legacy record must retire to delivered, got %+v", r2)
		}
	})

	t.Run("binding write failure then restart fails explicitly instead of stalling or blocking manual retry with 409", func(t *testing.T) {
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
		srv1.setSuper(sp1)
		h1 := newExtHost(srv1, sp1, dir)
		srv1.setExt(h1)

		c, r := seedDedicatedLarkConv(t, sp1, h1, "oc_bind_write_fail", larkOwner)
		const wantMsg = "绑定写库失败重启后可重新点重试"
		orphanPane := f.add("wBindFail", "label", "larkx-bindfail-me", "claude", t.TempDir())
		f.mu.Lock()
		f.panes[orphanPane].sim = true
		f.panes[orphanPane].status = "idle"
		f.panes[orphanPane].screen = workerIdleScreen("claude")
		f.mu.Unlock()

		// Simulate binding persistence failing right after Spawn: worker is persisted,
		// but trigger still has ConvChannel!=nil and ConvRetryWorker=nil on disk.
		sp1.mu.Lock()
		r.Text, r.LarkText = wantMsg, wantMsg
		r.Status = "queued"
		r.WaitForConvWorker = true
		r.ConvRetried = true
		r.ConvChannel = &convChannelTarget{Kind: "claude", Manual: true}
		r.ConvRetryWorker = nil
		orphan := &Worker{
			Name: "larkx-bindfail-me", InstanceID: "inst-bindfail", Kind: "claude",
			Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: orphanPane, WorkspaceID: "wBindFail", Status: "idle",
			CreatedAt: r.At.Add(2 * time.Second),
		}
		sp1.st.Workers[orphan.Name] = orphan
		h1.store.update(c.ID, func(x *InboxConv) {
			x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = orphan.Name })
		})
		if err := sp1.flushLocked(); err != nil {
			sp1.mu.Unlock()
			t.Fatal(err)
		}
		sp1.mu.Unlock()
		_ = sp1.db.Close()
		_ = h1.store.db.Close()

		srv2 := &Server{herdr: hrd, dataDir: dir, home: home}
		sp2, err := restartedSuper(srv2, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sp2.db.Close() })
		srv2.setSuper(sp2)
		h2 := newExtHost(srv2, sp2, dir)
		t.Cleanup(func() { _ = h2.store.db.Close() })
		srv2.setExt(h2)

		// Tick immediately fails explicitly (clearing ConvChannel) instead of stalling 6+ ticks.
		sp2.tick(t.Context())
		sp2.mu.Lock()
		r2 := sp2.st.trigger(r.ID)
		if r2 == nil || r2.Status != "failed" || !r2.WaitForConvWorker || r2.ConvChannel != nil || r2.ConvRetryWorker != nil {
			sp2.mu.Unlock()
			t.Fatalf("binding-write-failed trigger must fail explicitly with ConvChannel cleared: %+v", r2)
		}
		sp2.mu.Unlock()

		// Manual retry is NOT stuck on 409 "正在换通道重试中": stops orphan, returns 202, delivers ONCE.
		body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default","worker":"larkx-bindfail-me"}`, r.ID)
		rec := httptest.NewRecorder()
		srv2.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("manual retry after binding-write failure recovery: status=%d body=%s, want 202", rec.Code, rec.Body.String())
		}
		sp2.tick(t.Context())
		waitConvStartClear(h2, c.ID)
		sp2.tick(t.Context())
		sp2.tick(t.Context())

		sp2.mu.Lock()
		c2, _ := h2.store.conv(c.ID)
		newW := sp2.convWorkerForLocked(c2, "", true)
		newPane := ""
		if newW != nil {
			newPane = newW.PaneID
		}
		sp2.mu.Unlock()
		f.mu.Lock()
		var said []string
		if p := f.panes[newPane]; p != nil {
			said = append([]string(nil), p.said...)
		}
		f.mu.Unlock()
		if len(said) != 1 || !strings.Contains(said[0], wantMsg) {
			t.Fatalf("manual retry after binding-write failure must deliver ONCE, got %d: %q", len(said), said)
		}
	})
}

// TestConvRetryWorkspaceNonRootPaneMustStopBeforeRetry covers the shared
// stop path when a worker has WorkspaceID != "", PaneID == "", root :p1 is
// already gone, and a non-root pane (:p2) is still running. Manual retry
// (default and explicit backup slot), hard-quota-fail-then-manual, and
// auto-fallback must all refuse to requeue/spawn while :p2 cannot be closed,
// preserve the old worker association, and succeed cleanly (1 new session,
// delivered once) once :p2 actually closes.
func TestConvRetryWorkspaceNonRootPaneMustStopBeforeRetry(t *testing.T) {
	setupP2 := func(t *testing.T, chat string, closeErr *HerdrError) (*fakeHerdr, *Super, *extHost, *Server, InboxConv, *Trigger, *Worker) {
		t.Helper()
		f := newFakeHerdr(t)
		f.closeError = closeErr
		f.onCreate = func(p *fakePane) { p.sim = true; p.status = "idle" }
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial
		sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }
		seedDispatchFailover(sp, []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude"},
		})
		c, r := seedDedicatedLarkConv(t, sp, h, chat, larkOwner)
		const wantMsg = "非根窗格 p2 停掉前不能重开"
		f.mu.Lock()
		f.ws["w-p2"] = "label"
		f.panes["w-p2:p2"] = &fakePane{ws: "w-p2", name: "old-p2", kind: "codex", status: "working"}
		f.mu.Unlock()

		sp.mu.Lock()
		r.Text, r.LarkText, r.Status, r.WaitForConvWorker = wantMsg, wantMsg, "delivered", false
		old := &Worker{
			Name: "old-p2", Kind: "codex", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			PaneID: "", WorkspaceID: "w-p2", Status: "working", ConvTrigger: r.ID,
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
		return f, sp, h, srv, c, r, old
	}

	assertP2BlocksAndRecovers := func(t *testing.T, channelID string) {
		t.Helper()
		f, sp, h, srv, c, r, old := setupP2(t, "oc_p2_manual_"+channelID, &HerdrError{Code: "pane_busy", Message: "cannot stop"})

		body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":%q,"worker":"old-p2"}`, r.ID, channelID)
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), convRetryOldSessionRunningCode) {
			t.Fatalf("channel %s while p2 close fails: status=%d body=%s, want 409 %s", channelID, rec.Code, rec.Body.String(), convRetryOldSessionRunningCode)
		}
		if !strings.Contains(rec.Body.String(), `"pane_id":"w-p2:p2"`) {
			t.Fatalf("409 response should link directly to blocking pane w-p2:p2, got %s", rec.Body.String())
		}
		sp.mu.Lock()
		if old.Ended || old.Stopped || old.WorkspaceID != "w-p2" || r.Status == "queued" || liveConvWorkersCount(sp, c.ID, true) != 1 {
			sp.mu.Unlock()
			t.Fatalf("failed p2 stop must preserve old worker and not requeue: old=%+v r=%+v", old, r)
		}
		sp.mu.Unlock()

		// Once p2 can be closed cleanly, retrying closes w-p2:p2, opens ONE new worker,
		// and delivers the original message ONCE.
		f.mu.Lock()
		f.closeError = nil
		f.mu.Unlock()

		rec2 := httptest.NewRecorder()
		srv.superConvRetryChannel(rec2, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		if rec2.Code != http.StatusAccepted {
			t.Fatalf("channel %s after p2 close allowed: status=%d body=%s, want 202", channelID, rec2.Code, rec2.Body.String())
		}
		f.mu.Lock()
		p2Gone := f.panes["w-p2:p2"] == nil
		f.mu.Unlock()
		if !p2Gone {
			t.Fatal("expected w-p2:p2 to be closed before 202")
		}

		sp.tick(t.Context())
		waitConvStartClear(h, c.ID)
		sp.tick(t.Context())
		sp.tick(t.Context())

		sp.mu.Lock()
		newW := sp.convWorkerForLocked(c, "", true)
		if newW == nil || newW.PaneID == "" || liveConvWorkersCount(sp, c.ID, true) != 1 || r.Status != "delivered" {
			sp.mu.Unlock()
			t.Fatalf("post-recovery state mismatch: newW=%+v live=%d status=%q", newW, liveConvWorkersCount(sp, c.ID, true), r.Status)
		}
		newPane := newW.PaneID
		sp.mu.Unlock()
		f.mu.Lock()
		said := append([]string(nil), f.panes[newPane].said...)
		f.mu.Unlock()
		if len(said) != 1 || !strings.Contains(said[0], "非根窗格 p2 停掉前不能重开") {
			t.Fatalf("new pane %s must receive original message ONCE, got %d: %q", newPane, len(said), said)
		}
	}

	t.Run("manual retry default channel blocks while p2 close fails then succeeds once", func(t *testing.T) {
		assertP2BlocksAndRecovers(t, "default")
	})

	t.Run("manual retry explicit backup channel d1 blocks while p2 close fails then succeeds once", func(t *testing.T) {
		assertP2BlocksAndRecovers(t, "d1")
	})

	t.Run("hard quota fail then manual retry still blocks while p2 alive", func(t *testing.T) {
		_, sp, _, srv, c, r, old := setupP2(t, "oc_p2_hq_then_manual", &HerdrError{Code: "pane_busy", Message: "cannot stop"})

		sp.failWorkerHardQuota(context.Background(), old, "API Error: 429 quota exceeded")
		sp.mu.Lock()
		if old.Ended || old.Stopped || old.WorkspaceID != "w-p2" || r.Status == "queued" {
			sp.mu.Unlock()
			t.Fatalf("hard quota with p2 close error must keep old intact: old=%+v r=%+v", old, r)
		}
		sp.mu.Unlock()

		body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":"default","worker":"old-p2"}`, r.ID)
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), convRetryOldSessionRunningCode) {
			t.Fatalf("manual retry after hard-quota p2 failure: status=%d body=%s, want 409 %s", rec.Code, rec.Body.String(), convRetryOldSessionRunningCode)
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if old.Ended || old.Stopped || old.WorkspaceID != "w-p2" || r.Status == "queued" || liveConvWorkersCount(sp, c.ID, true) != 1 {
			t.Fatalf("manual retry after hard-quota p2 failure must not spawn duplicate: old=%+v r=%+v", old, r)
		}
	})

	t.Run("auto fallback blocks while p2 close fails then delivers once when p2 closes", func(t *testing.T) {
		f, sp, h, _, c, r, old := setupP2(t, "oc_p2_auto", &HerdrError{Code: "pane_busy", Message: "cannot stop"})
		sp.mu.Lock()
		old.RuntimeError = false
		old.LastFailedTrigger = ""
		sp.mu.Unlock()

		proveConvTurn(sp, old, r)
		switched, stopBlocked := sp.tryAutoFallbackConvWithStop(context.Background(), old, r, "API Error: 429 quota exceeded")
		if switched || !stopBlocked {
			t.Fatalf("auto fallback while p2 close fails: switched=%v stopBlocked=%v, want false/true", switched, stopBlocked)
		}
		sp.mu.Lock()
		if old.Ended || old.Stopped || old.WorkspaceID != "w-p2" || r.Status == "queued" || liveConvWorkersCount(sp, c.ID, true) != 1 {
			sp.mu.Unlock()
			t.Fatalf("auto fallback p2 failure must preserve old worker: old=%+v r=%+v", old, r)
		}
		sp.mu.Unlock()

		// Allow close and retry auto-fallback: must close w-p2:p2, spawn ONE worker, deliver ONCE.
		f.mu.Lock()
		f.closeError = nil
		f.mu.Unlock()
		sp.mu.Lock()
		old.RuntimeError = false
		old.LastFailedTrigger = ""
		sp.mu.Unlock()

		switched, stopBlocked = sp.tryAutoFallbackConvWithStop(context.Background(), old, r, "API Error: 429 quota exceeded")
		if !switched || stopBlocked {
			t.Fatalf("auto fallback after p2 close allowed: switched=%v stopBlocked=%v, want true/false", switched, stopBlocked)
		}
		f.mu.Lock()
		p2Gone := f.panes["w-p2:p2"] == nil
		f.mu.Unlock()
		if !p2Gone {
			t.Fatal("expected w-p2:p2 closed by auto fallback")
		}
		sp.tick(t.Context())
		waitConvStartClear(h, c.ID)
		sp.tick(t.Context())
		sp.tick(t.Context())

		sp.mu.Lock()
		newW := sp.convWorkerForLocked(c, "", true)
		if newW == nil || newW.PaneID == "" || liveConvWorkersCount(sp, c.ID, true) != 1 || r.Status != "delivered" {
			sp.mu.Unlock()
			t.Fatalf("auto fallback post-p2 recovery mismatch: newW=%+v live=%d status=%q", newW, liveConvWorkersCount(sp, c.ID, true), r.Status)
		}
		newPane := newW.PaneID
		sp.mu.Unlock()
		f.mu.Lock()
		said := append([]string(nil), f.panes[newPane].said...)
		f.mu.Unlock()
		if len(said) != 1 || !strings.Contains(said[0], "非根窗格 p2 停掉前不能重开") {
			t.Fatalf("auto fallback new pane %s must receive message ONCE, got %d: %q", newPane, len(said), said)
		}
	})
}

// Stopping for a retry closes only panes that are provably the old session's.
// All four ways to stop (retry button, picked channel, automatic switch, hard
// quota) follow the same rule.
func TestConvRetryStopsOnlyItsOwnPanes(t *testing.T) {
	const rootPane, userPane, agentPane = "w-user:p1", "w-user:p2", "w-user:p3"
	type env struct {
		f    *fakeHerdr
		sp   *Super
		srv  *Server
		h    *extHost
		conv InboxConv
		trig *Trigger
		old  *Worker
	}
	setup := func(t *testing.T, agent, root *fakePane) env {
		t.Helper()
		f := newFakeHerdr(t)
		f.onCreate = func(p *fakePane) { p.sim = true; p.status = "idle" }
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial
		sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
		t.Cleanup(func() { waitRouterLaunch(t, sp) })
		seedDispatchFailover(sp, []RouterFallbackTarget{{ID: "d1", Enabled: true, Kind: "claude"}})
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_own_panes", larkOwner)
		f.mu.Lock()
		f.ws["w-user"] = "old-user"
		f.panes[userPane] = &fakePane{ws: "w-user", foregroundPID: 4242}
		if agent != nil {
			agent.ws = "w-user"
			f.panes[agentPane] = agent
		}
		if root != nil {
			root.ws = "w-user"
			f.panes[rootPane] = root
		}
		f.mu.Unlock()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		r.Status, r.WaitForConvWorker = "delivered", false
		old := &Worker{
			Name: "old-user", Kind: "codex", Session: "own-session", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
			WorkspaceID: "w-user", Status: "working", ConvTrigger: r.ID, CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[old.Name] = old
		h.store.update(c.ID, func(x *InboxConv) {
			x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = old.Name })
		})
		if err := sp.flushLocked(); err != nil {
			t.Fatal(err)
		}
		return env{f, sp, srv, h, c, r, old}
	}
	click := func(channel string) func(*testing.T, env, bool) {
		return func(t *testing.T, e env, wantStopped bool) {
			t.Helper()
			e.sp.mu.Lock()
			e.old.RuntimeError, e.old.LastFailedTrigger = true, e.trig.ID
			e.sp.mu.Unlock()
			body := fmt.Sprintf(`{"trigger_id":%q,"channel_id":%q,"worker":"old-user"}`, e.trig.ID, channel)
			rec := httptest.NewRecorder()
			e.srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", strings.NewReader(body)))
			if wantStopped && rec.Code != http.StatusAccepted {
				t.Fatalf("status=%d body=%s, want 202", rec.Code, rec.Body.String())
			}
			if !wantStopped && (rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), convRetryOldSessionRunningCode)) {
				t.Fatalf("status=%d body=%s, want 409 %s", rec.Code, rec.Body.String(), convRetryOldSessionRunningCode)
			}
		}
	}
	stops := map[string]func(*testing.T, env, bool){
		"channel": click("d1"), // the retry button takes the same way with "default"
		"auto": func(t *testing.T, e env, wantStopped bool) {
			switched, blocked := e.sp.tryAutoFallbackConvWithStop(t.Context(), e.old, e.trig, "API Error: 429 quota exceeded")
			if switched != wantStopped || blocked == wantStopped {
				t.Fatalf("switched=%v blocked=%v, want stopped=%v", switched, blocked, wantStopped)
			}
		},
		"hard quota": func(t *testing.T, e env, _ bool) {
			e.sp.failWorkerHardQuota(t.Context(), e.old, "API Error: 429 quota exceeded")
		},
	}
	idleShell := func() *fakePane { return &fakePane{status: "unknown", screen: "user@host:~$ ", shellPID: 100} }
	busyShell := func() *fakePane {
		return &fakePane{status: "unknown", screen: "user@host:~$ make", shellPID: 100, foregroundPID: 200}
	}
	cases := []struct {
		name        string
		agent       func() *fakePane
		wantStopped bool
		root        func() *fakePane // nil: the root pane is gone
		plain       bool             // agent is a terminal left by an agent that exited
		recorded    bool             // only when the record points at the agent pane
		remembered  string           // pane still remembered under the worker's name
	}{
		{name: "user terminal only", agent: func() *fakePane { return nil }, wantStopped: true},
		{name: "same session by name", agent: func() *fakePane { return &fakePane{name: "old-user", kind: "codex", status: "working"} }, wantStopped: true},
		{name: "same session by id", agent: func() *fakePane { return &fakePane{kind: "codex", session: "own-session", status: "working"} }, wantStopped: true},
		{name: "unnamed agent", agent: func() *fakePane { return &fakePane{kind: "codex", status: "working"} }},
		{name: "other session under the same name", agent: func() *fakePane {
			return &fakePane{name: "old-user", kind: "codex", session: "other-session", status: "working"}
		}},
		{name: "other engine", agent: func() *fakePane { return &fakePane{kind: "claude", status: "idle"} }},
		{name: "exited to a plain terminal", agent: idleShell, wantStopped: true, plain: true},
		{name: "same session beside an idle root shell", agent: func() *fakePane {
			return &fakePane{name: "old-user", kind: "codex", status: "working"}
		}, wantStopped: true, root: idleShell, recorded: true},
		{name: "same engine reopened by the user in the root pane", agent: func() *fakePane { return nil },
			root: func() *fakePane { return &fakePane{kind: "codex", status: "working"} }, remembered: rootPane},
		{name: "same engine reopened by the user in the followed pane", agent: func() *fakePane {
			return &fakePane{kind: "codex", status: "working"}
		}, remembered: agentPane, recorded: true},
		{name: "own session in the root pane", agent: func() *fakePane { return nil },
			root: func() *fakePane { return &fakePane{name: "old-user", kind: "codex", status: "idle"} }, wantStopped: true},
		{name: "same session with an unsent draft", agent: func() *fakePane {
			return &fakePane{name: "old-user", kind: "codex", status: "idle", screen: "› 还没发出去的话"}
		}},
		{name: "same session beside a root shell in use", agent: func() *fakePane {
			return &fakePane{name: "old-user", kind: "codex", status: "working"}
		}, root: busyShell, recorded: true},
	}
	// The record can follow a session to another pane than the root.
	recorded := map[string]func(*testing.T, env, bool){}
	for name, stop := range stops {
		recorded[name+" with a recorded pane"] = func(t *testing.T, e env, wantStopped bool) {
			t.Helper()
			e.sp.mu.Lock()
			e.old.PaneID = agentPane
			e.sp.mu.Unlock()
			stop(t, e, wantStopped)
		}
	}
	maps.Copy(stops, recorded)
	for name, stop := range stops {
		for _, tc := range cases {
			if _, ok := recorded[name]; tc.recorded && !ok {
				continue
			}
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				var root *fakePane
				if tc.root != nil {
					root = tc.root()
				}
				e := setup(t, tc.agent(), root)
				proveConvTurn(e.sp, e.old, e.trig)
				if tc.remembered != "" {
					e.sp.s.herdr.Remember(tc.remembered, "old-user")
				}
				stop(t, e, tc.wantStopped)
				for range 2 {
					e.sp.tick(t.Context())
					waitConvStartClear(e.h, e.conv.ID)
				}
				e.sp.tick(t.Context())

				creates := e.f.count("workspace.create")
				e.f.mu.Lock()
				defer e.f.mu.Unlock()
				if p := e.f.panes[userPane]; p == nil || len(p.sentKeys) != 0 {
					t.Fatalf("the user's terminal must stay open and untouched, got %+v", p)
				}
				prompts := 0
				for id, p := range e.f.panes {
					if id != userPane && id != agentPane && id != rootPane {
						prompts += len(p.said)
					}
				}
				agent := e.f.panes[agentPane]
				if tc.remembered == rootPane {
					agent = e.f.panes[rootPane]
				}
				if tc.wantStopped {
					if tc.plain != (agent != nil && len(agent.sentKeys) == 0) || e.f.panes[rootPane] != nil || prompts != 1 || creates != 1 {
						t.Fatalf("want the old session closed and one replacement asked once: agent=%+v prompts=%d creates=%d", agent, prompts, creates)
					}
					return
				}
				if agent == nil || len(agent.sentKeys) != 0 || creates != 0 {
					t.Fatalf("an unidentified agent must be left alone with no replacement: agent=%+v creates=%d", agent, creates)
				}
				e.sp.mu.Lock()
				defer e.sp.mu.Unlock()
				if e.old.Stopped || e.old.WorkspaceID != "w-user" || e.trig.Status == "queued" {
					t.Fatalf("the old association must be kept: old=%+v trigger=%+v", e.old, e.trig)
				}
				if !slices.ContainsFunc(e.sp.st.Entries, func(x *Entry) bool { return strings.Contains(x.Text, convRetryOldSessionRunningMsg) }) &&
					!strings.HasPrefix(name, "channel") { // those get the 409
					t.Fatal("want a visible notice that the old session was not stopped")
				}
			})
		}
	}
}

// A retry accepted before a restart must not ask again once the original
// request has an answer, even when no replacement worker has started yet.
func TestConvRetryAnsweredBeforeReplacementStarts(t *testing.T) {
	setup := func(t *testing.T) (*fakeHerdr, *Super, *extHost, InboxConv, *Trigger) {
		t.Helper()
		f := newFakeHerdr(t)
		f.onCreate = func(p *fakePane) { p.sim = true; p.status = "idle" }
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"claude", "codex"}
		hrd.local.conn.dial = f.dial
		sp, h, _ := newConvRetryTestEnvWithHerdr(t, hrd)
		t.Cleanup(func() { waitRouterLaunch(t, sp) })
		c, r := seedDedicatedLarkConv(t, sp, h, "oc_answered_first", larkOwner)
		sp.mu.Lock()
		defer sp.mu.Unlock()
		r.Status, r.WaitForConvWorker, r.ConvRetried = "queued", true, true
		r.ConvChannel = &convChannelTarget{Kind: "claude", Manual: true}
		if err := sp.flushLocked(); err != nil {
			t.Fatal(err)
		}
		return f, sp, h, c, r
	}
	exec := func(t *testing.T, sp *Super, query string, args ...any) {
		t.Helper()
		if _, err := sp.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(t *testing.T, sp *Super, c InboxConv, r *Trigger) {
		t.Helper()
		exec(t, sp, `INSERT INTO ext_trigger_answers(conv, trigger_id, ref, state, at) VALUES(?, ?, 'ref-1', 'sent', ?)`, c.ID, r.ID, time.Now().Unix())
	}
	run := func(t *testing.T, sp *Super, h *extHost, c InboxConv) {
		t.Helper()
		for range 4 {
			sp.tick(t.Context())
			waitConvStartClear(h, c.ID)
		}
	}
	prompts := func(f *fakeHerdr) int {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, p := range f.panes {
			n += len(p.said)
		}
		return n
	}
	status := func(sp *Super, r *Trigger) string {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return r.Status
	}

	t.Run("answered request starts nothing", func(t *testing.T) {
		f, sp, h, c, r := setup(t)
		answer(t, sp, c, r)
		run(t, sp, h, c)
		if n, s := prompts(f), status(sp, r); n != 0 || s != "delivered" {
			t.Fatalf("prompts=%d status=%q, want 0 and delivered", n, s)
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if n := liveConvWorkersCount(sp, c.ID, true); n != 0 {
			t.Fatalf("started %d workers for an answered request", n)
		}
	})
	t.Run("unreadable answers hold delivery until they can be read", func(t *testing.T) {
		f, sp, h, c, r := setup(t)
		exec(t, sp, `ALTER TABLE ext_trigger_answers RENAME TO ext_trigger_answers_away`)
		run(t, sp, h, c)
		if n, s := prompts(f), status(sp, r); n != 0 || s != "queued" {
			t.Fatalf("prompts=%d status=%q, want 0 and queued", n, s)
		}
		exec(t, sp, `ALTER TABLE ext_trigger_answers_away RENAME TO ext_trigger_answers`)
		run(t, sp, h, c)
		if n := prompts(f); n != 1 {
			t.Fatalf("prompts=%d after recovery, want 1", n)
		}
	})
	t.Run("answer arriving after routing stops the delivery", func(t *testing.T) {
		_, sp, _, c, r := setup(t)
		w := &Worker{Name: "larkx-late-me", InstanceID: "inst-late", Kind: "claude", Thread: r.Thread, Conv: c.ID,
			OwnerSession: true, PaneID: "w-late:p1", WorkspaceID: "w-late", Status: "idle", CreatedAt: time.Now()}
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		r.ConvChannel, r.ConvRetryWorker, r.Targets = nil, newConvRetryWorkerBinding(w), []string{w.Name}
		sp.mu.Unlock()
		answer(t, sp, c, r)
		if _, _, _, ok := sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{r}); ok || len(r.Deliveries) != 0 || status(sp, r) != "delivered" {
			t.Fatalf("answered request must be settled, not submitted: ok=%v trigger=%+v", ok, r)
		}

		exec(t, sp, `DELETE FROM ext_trigger_answers`)
		sp.mu.Lock()
		r.Status, r.Targets = "queued", []string{w.Name}
		sp.mu.Unlock()
		exec(t, sp, `ALTER TABLE ext_trigger_answers RENAME TO ext_trigger_answers_away`)
		if _, _, _, ok := sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{r}); ok || status(sp, r) != "queued" {
			t.Fatalf("unreadable answers must hold the request: ok=%v trigger=%+v", ok, r)
		}
		exec(t, sp, `ALTER TABLE ext_trigger_answers_away RENAME TO ext_trigger_answers`)
		if _, _, _, ok := sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{r}); !ok {
			t.Fatal("the same request without an answer must be submitted")
		}
	})
}

// Copying attachments to another computer can take long enough for an answer to
// arrive after delivery has begun. Nothing may be typed then.
func TestConvRetryAnsweredWhileAttachmentsUpload(t *testing.T) {
	for _, tc := range []struct{ name, during, wantStatus string }{
		{"answered", `INSERT INTO ext_trigger_answers(conv, trigger_id, ref, state, at) SELECT ?, ?, 'ref-1', 'sent', 1`, "delivered"},
		{"answers unreadable", `ALTER TABLE ext_trigger_answers RENAME TO ext_trigger_answers_away`, "queued"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			hrd := newHerdr("", "test", t.TempDir())
			hrd.local.Online = true
			hrd.local.conn.dial = newFakeHerdr(t).dial
			sp, h, _ := newConvRetryTestEnvWithHerdr(t, hrd)
			c, r := seedDedicatedLarkConv(t, sp, h, "oc_upload", larkOwner)
			pane := f.add("w-up", "larkx-up-me", "larkx-up-me", "claude", t.TempDir())
			f.panes[pane].sim, f.panes[pane].status = true, "idle"
			image := filepath.Join(t.TempDir(), "image.png")
			if err := os.WriteFile(image, []byte("test"), 0o600); err != nil {
				t.Fatal(err)
			}
			uploads := 0
			hrd.attach(&Machine{ID: "node", Online: true, conn: &herdrConn{dial: f.dial}, client: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					rec := httptest.NewRecorder()
					if req.URL.Path != "/api/uploads" {
						writeJSON(rec, http.StatusOK, map[string]any{})
						return rec.Result(), nil
					}
					uploads++
					var args []any
					if strings.Contains(tc.during, "?") {
						args = []any{c.ID, r.ID}
					}
					if _, err := sp.db.Exec(tc.during, args...); err != nil {
						t.Error(err)
					}
					writeJSON(rec, http.StatusOK, map[string]any{"path": "/tmp/image.png"})
					return rec.Result(), nil
				}),
			}})
			w := &Worker{Name: "larkx-up-me", InstanceID: "inst-up", Kind: "claude", Thread: r.Thread, Conv: c.ID, OwnerSession: true,
				PaneID: join(pane, "node"), WorkspaceID: join("w-up", "node"), Machine: "node", Status: "idle", CreatedAt: time.Now()}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			r.Status, r.WaitForConvWorker, r.ConvRetried = "queued", true, true
			r.ConvRetryWorker, r.Targets, r.LarkImages = newConvRetryWorkerBinding(w), []string{w.Name}, []string{image}
			err := sp.flushLocked()
			sp.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			sp.deliverWithoutCompact(t.Context(), w.Name, []*Trigger{r})

			f.mu.Lock()
			defer f.mu.Unlock()
			sp.mu.Lock()
			defer sp.mu.Unlock()
			if uploads != 1 || len(f.panes[pane].said) != 0 {
				t.Fatalf("uploads=%d prompts=%q, want 1 upload and nothing typed", uploads, f.panes[pane].said)
			}
			if r.Status != tc.wantStatus || len(r.Deliveries) != 0 || w.ConvTrigger != "" {
				t.Fatalf("want status %s with the attempt released: trigger=%+v ConvTrigger=%q", tc.wantStatus, r, w.ConvTrigger)
			}
		})
	}
}
