package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func loadEntryRetryTriggerFromDB(t *testing.T, sp *Super, id string) string {
	t.Helper()
	var raw string
	if err := sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read entry %s from db: %v", id, err)
	}
	var e Entry
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		t.Fatalf("decode entry %s: %v", id, err)
	}
	return e.RetryTrigger
}

func TestConvRetryClearsErrorEntryAndPreservesOtherFailure(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv1, t1 := seedDedicatedLarkConv(t, sp, h, "oc_retry_clear_1", larkOwner)
	conv2, t2 := seedDedicatedLarkConv(t, sp, h, "oc_retry_clear_2", larkOwner)

	sp.mu.Lock()
	t1.Status = "delivered"
	t2.Status = "delivered"
	w1 := &Worker{
		Name: "larkx-clear-1", Kind: "claude", Thread: conv1.threadOf(""), Conv: conv1.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "找不到会话记录", LastFailedTrigger: t1.ID, CreatedAt: now,
	}
	w2 := &Worker{
		Name: "larkx-clear-2", Kind: "claude", Thread: conv2.threadOf(""), Conv: conv2.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "HTTP 503", LastFailedTrigger: t2.ID, CreatedAt: now,
	}
	sp.st.Workers[w1.Name] = w1
	sp.st.Workers[w2.Name] = w2
	sp.notifyConvErrorLocked(w1, t1.ID, "专属助手 larkx-clear-1 出错")
	sp.notifyConvErrorLocked(w2, t2.ID, "专属助手 larkx-clear-2 出错")
	e1 := sp.st.Entries[len(sp.st.Entries)-2]
	e2 := sp.st.Entries[len(sp.st.Entries)-1]
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	body, _ := json.Marshal(map[string]string{
		"trigger_id": t1.ID, "worker": w1.Name, "channel_id": "backup1",
	})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}

	sp.mu.Lock()
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if w1.RuntimeError || w1.LastFailedTrigger != "" || w1.LastError != "" {
		sp.mu.Unlock()
		t.Fatalf("retried worker error not cleared: %+v", w1)
	}
	if e1.RetryTrigger != "" || e1.RetryConv != "" {
		sp.mu.Unlock()
		t.Fatalf("retried error card still has retry_trigger=%q conv=%q", e1.RetryTrigger, e1.RetryConv)
	}
	if !w2.RuntimeError || w2.LastFailedTrigger != t2.ID {
		sp.mu.Unlock()
		t.Fatalf("unrelated worker failure was clobbered: %+v", w2)
	}
	if e2.RetryTrigger != t2.ID {
		sp.mu.Unlock()
		t.Fatalf("unrelated error card was clobbered: got %q want %q", e2.RetryTrigger, t2.ID)
	}
	sp.mu.Unlock()

	if got := loadEntryRetryTriggerFromDB(t, sp, e1.ID); got != "" {
		t.Fatalf("db entry %s still has retry_trigger=%q", e1.ID, got)
	}
	if got := loadEntryRetryTriggerFromDB(t, sp, e2.ID); got != t2.ID {
		t.Fatalf("db entry %s lost retry_trigger: got %q want %q", e2.ID, got, t2.ID)
	}
}

func TestConvAutoFallbackClearsWorkerRuntimeErrorAndEntry(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, t1 := seedDedicatedLarkConv(t, sp, h, "oc_auto_fb_clear", larkOwner)
	sp.mu.Lock()
	t1.Status = "delivered"
	w := &Worker{
		Name: "larkx-autofb", Kind: "claude", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
		Status: "idle", ConvTrigger: t1.ID, RuntimeError: true, LastError: "HTTP 429", LastFailedTrigger: t1.ID, CreatedAt: now,
	}
	sp.st.Workers[w.Name] = w
	sp.notifyConvErrorLocked(w, t1.ID, "专属助手额度受限")
	e1 := sp.st.Entries[len(sp.st.Entries)-1]
	_, switched := sp.tryAutoFallbackConvLocked(w, conv.ID, t1, workerTargetRef(w), "429 quota exceeded")
	sp.mu.Unlock()

	if !switched {
		t.Fatal("expected auto fallback to switch")
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if w.RuntimeError || w.LastError != "" || w.LastFailedTrigger != "" {
		t.Fatalf("auto fallback left stale error on old worker: runtime=%v err=%q trig=%q", w.RuntimeError, w.LastError, w.LastFailedTrigger)
	}
	if e1.RetryTrigger != "" {
		t.Fatalf("auto fallback left stale retry_trigger=%q on card", e1.RetryTrigger)
	}
}

func TestConvLaunchClearsPreviousRuntimeErrorWithoutClobberingOtherScope(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, t1 := seedDedicatedLarkConv(t, sp, h, "oc_launch_clear", larkOwner)
	thread := conv.threadOf("")
	sp.mu.Lock()
	t1.Status = "delivered"
	t2, th := sp.prepareTriggerLocked(larkSource, thread, "owner", "新消息", "om_new", "", "")
	t2.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	sp.publishTriggerLocked(t2, th)
	tOther, thOther := sp.prepareTriggerLocked(larkSource, thread, "other", "别人的问题", "om_other", "", "")
	tOther.LarkRequest = &larkRequest{Actor: larkRestricted, Sender: "u_other"}
	sp.publishTriggerLocked(tOther, thOther)

	prevOwner := &Worker{
		Name: "larkx-prev-me", Kind: "claude", Thread: thread, Conv: conv.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "找不到会话记录", LastFailedTrigger: t1.ID, CreatedAt: now.Add(-time.Minute),
	}
	otherScope := &Worker{
		Name: "larkx-prev-other", Kind: "claude", Thread: thread, Conv: conv.ID, OwnerSession: false,
		Status: "idle", RuntimeError: true, LastError: "HTTP 502", LastFailedTrigger: tOther.ID, CreatedAt: now.Add(-time.Minute),
	}
	nextOwner := &Worker{
		Name: "larkx-next-me", Kind: "codex", Thread: thread, Conv: conv.ID, OwnerSession: true,
		Status: "idle", CreatedAt: now,
	}
	sp.st.Workers[prevOwner.Name] = prevOwner
	sp.st.Workers[otherScope.Name] = otherScope
	sp.st.Workers[nextOwner.Name] = nextOwner
	sp.notifyConvErrorLocked(prevOwner, t1.ID, "owner error")
	eOwner := sp.st.Entries[len(sp.st.Entries)-1]
	sp.notifyConvErrorLocked(otherScope, tOther.ID, "other error")
	eOther := sp.st.Entries[len(sp.st.Entries)-1]

	h.clearConvLaunchFailureStateLocked(nextOwner, conv.ID, t2)
	sp.mu.Unlock()

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if prevOwner.RuntimeError || prevOwner.LastError != "" || prevOwner.LastFailedTrigger != "" {
		t.Fatalf("previous owner worker still has stale error: %+v", prevOwner)
	}
	if eOwner.RetryTrigger != "" {
		t.Fatalf("previous owner card still has retry_trigger=%q", eOwner.RetryTrigger)
	}
	if !otherScope.RuntimeError || otherScope.LastFailedTrigger != tOther.ID || eOther.RetryTrigger != tOther.ID {
		t.Fatalf("different OwnerSession failure was wrongly cleared: worker=%+v entry=%q", otherScope, eOther.RetryTrigger)
	}
}

func TestConvSuccessReplyClearsStaleWorkerAndCardErrors(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 0, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	f, rollout := newConvBackgroundWorker(t)
	now := time.Now()
	f.sp.nowFn = func() time.Time { return now }

	f.sp.mu.Lock()
	t1 := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	t1.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	t2 := f.sp.ingestLocked(larkSource, f.worker.Thread, "owner", "后来正常这轮", "", f.worker.Name, "")
	t2.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	tOther := f.sp.ingestLocked(larkSource, f.worker.Thread, "other", "非本人失败", "", "", "")
	tOther.LarkRequest = &larkRequest{Actor: larkRestricted, Sender: "u_other"}

	f.worker.OwnerSession = true
	f.worker.RuntimeError = true
	f.worker.LastError = "找不到会话记录"
	f.worker.LastFailedTrigger = t1.ID
	f.worker.ConvTrigger = t2.ID

	oldEnded := &Worker{
		Name: "larkx-old-hq-me", Kind: "claude", Thread: f.worker.Thread, Conv: f.worker.Conv, OwnerSession: true,
		Status: "error", Ended: true, RuntimeError: true, LastError: "额度耗尽", LastFailedTrigger: t1.ID, CreatedAt: now.Add(-time.Hour),
	}
	otherW := &Worker{
		Name: "larkx-other-scope", Kind: "claude", Thread: f.worker.Thread, Conv: f.worker.Conv, OwnerSession: false,
		Status: "idle", RuntimeError: true, LastError: "HTTP 500", LastFailedTrigger: tOther.ID, CreatedAt: now.Add(-time.Minute),
	}
	f.sp.st.Workers[oldEnded.Name] = oldEnded
	f.sp.st.Workers[otherW.Name] = otherW
	f.sp.notifyConvErrorLocked(f.worker, t1.ID, "先前出错")
	e1 := f.sp.st.Entries[len(f.sp.st.Entries)-1]
	f.sp.notifyConvErrorLocked(otherW, tOther.ID, "非本人出错")
	eOther := f.sp.st.Entries[len(f.sp.st.Entries)-1]
	f.sp.mu.Unlock()

	f.pane.status, f.worker.Status = "done", "done"
	appendLog(t, rollout, `{"type":"event_msg","payload":{"type":"task_started","turn_id":"1"}}`+"\n")
	appendCodexUserPrompt(t, rollout, f.sp.deliveryPrompt(f.worker.Name, "duomu", []*Trigger{t2}, larkDelivery{actor: larkOwner, mode: larkOwner}, false, 0))
	appendCodexAssistant(t, rollout, "正常答复好了。")
	appendLog(t, rollout, `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1"}}`+"\n")

	f.sp.workerSettled(context.Background(), f.worker, false)

	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	if f.worker.RuntimeError || f.worker.LastFailedTrigger != "" || f.worker.LastError != "" {
		t.Fatalf("live worker error not cleared after success: %+v", f.worker)
	}
	if oldEnded.RuntimeError || oldEnded.LastFailedTrigger != "" {
		t.Fatalf("old ended worker error on same owner scope not cleared after later success: %+v", oldEnded)
	}
	if e1.RetryTrigger != "" {
		t.Fatalf("prior error card still has retry_trigger=%q after later success", e1.RetryTrigger)
	}
	if !otherW.RuntimeError || otherW.LastFailedTrigger != tOther.ID || eOther.RetryTrigger != tOther.ID {
		t.Fatalf("different OwnerSession failure was wrongly cleared: worker=%+v entry=%q", otherW, eOther.RetryTrigger)
	}
}

func TestConvNewDeliveryClearsStaleCardOnlyOnSuccess(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, t1 := seedDedicatedLarkConv(t, sp, h, "oc_deliv_clear", larkOwner)
	thread := conv.threadOf("")
	sp.mu.Lock()
	t1.Status = "delivered"
	t2, th := sp.prepareTriggerLocked(larkSource, thread, "owner", "新消息", "om_new_deliv", "", "")
	t2.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	t2.Targets = []string{"larkx-deliv"}
	sp.publishTriggerLocked(t2, th)
	w := &Worker{
		Name: "larkx-deliv", Kind: "codex", Thread: thread, Conv: conv.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "找不到会话记录", LastFailedTrigger: t1.ID, CreatedAt: now,
	}
	sp.st.Workers[w.Name] = w
	sp.notifyConvErrorLocked(w, t1.ID, "旧错误")
	e1 := sp.st.Entries[len(sp.st.Entries)-1]

	// Failed delivery must NOT clear the prior error card.
	sp.finishDeliveryLocked(w.Name, []*Trigger{t2}, false, "send failed")
	if e1.RetryTrigger != t1.ID || !w.RuntimeError {
		sp.mu.Unlock()
		t.Fatalf("failed delivery wrongly cleared error: worker=%+v entry=%q", w, e1.RetryTrigger)
	}

	// Clean delivery MUST clear both worker error and the prior card button.
	t3, th3 := sp.prepareTriggerLocked(larkSource, thread, "owner", "再发一条", "om_new_deliv_2", "", "")
	t3.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	t3.Targets = []string{w.Name}
	sp.publishTriggerLocked(t3, th3)
	sp.finishDeliveryLocked(w.Name, []*Trigger{t3}, false, "")
	sp.mu.Unlock()

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if w.RuntimeError || w.LastFailedTrigger != "" || w.LastError != "" {
		t.Fatalf("clean delivery did not clear worker error: %+v", w)
	}
	if e1.RetryTrigger != "" {
		t.Fatalf("clean delivery did not clear prior card retry_trigger=%q", e1.RetryTrigger)
	}
}

func TestConvStopWorkerClearsErrorAndCardButton(t *testing.T) {
	f := newFakeHerdr(t)
	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online = true
	hrd.local.Agents = []string{"codex"}
	hrd.local.conn.dial = f.dial
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv1, t1 := seedDedicatedLarkConv(t, sp, h, "oc_stop_clear", larkOwner)
	conv2, t2 := seedDedicatedLarkConv(t, sp, h, "oc_stop_keep", larkOwner)
	pane := f.add("ws-stop", "label", "larkx-stop-me", "codex", t.TempDir())

	sp.mu.Lock()
	w1 := &Worker{
		Name: "larkx-stop-me", Kind: "codex", Thread: conv1.threadOf(""), Conv: conv1.ID, OwnerSession: true,
		Status: "idle", PaneID: pane, WorkspaceID: "ws-stop",
		RuntimeError: true, LastError: "找不到会话记录", LastFailedTrigger: t1.ID, CreatedAt: now,
	}
	w2 := &Worker{
		Name: "larkx-keep-me", Kind: "codex", Thread: conv2.threadOf(""), Conv: conv2.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "HTTP 500", LastFailedTrigger: t2.ID, CreatedAt: now,
	}
	sp.st.Workers[w1.Name] = w1
	sp.st.Workers[w2.Name] = w2
	sp.notifyConvErrorLocked(w1, t1.ID, "已跑完但挂红")
	e1 := sp.st.Entries[len(sp.st.Entries)-1]
	sp.notifyConvErrorLocked(w2, t2.ID, "别的会话未处理错误")
	e2 := sp.st.Entries[len(sp.st.Entries)-1]
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	if err := srv.stopWorkerGeneration(context.Background(), w1.Name, true, w1.CreatedAt); err != nil {
		t.Fatalf("stopWorkerGeneration: %v", err)
	}

	sp.mu.Lock()
	if w1.RuntimeError || w1.LastFailedTrigger != "" || !w1.Stopped {
		sp.mu.Unlock()
		t.Fatalf("stopped worker still has error: %+v", w1)
	}
	if e1.RetryTrigger != "" {
		sp.mu.Unlock()
		t.Fatalf("stopped worker card still has retry_trigger=%q", e1.RetryTrigger)
	}
	if !w2.RuntimeError || e2.RetryTrigger != t2.ID {
		sp.mu.Unlock()
		t.Fatalf("other conv failure was wrongly cleared: worker=%+v entry=%q", w2, e2.RetryTrigger)
	}
	sp.mu.Unlock()

	if got := loadEntryRetryTriggerFromDB(t, sp, e1.ID); got != "" {
		t.Fatalf("db entry %s still has retry_trigger=%q after stop", e1.ID, got)
	}
}

func TestConvStopWorkerWithInflightOrQueuedRequestNotifiesInsteadOfDropping(t *testing.T) {
	f := newFakeHerdr(t)
	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online = true
	hrd.local.Agents = []string{"codex"}
	hrd.local.conn.dial = f.dial
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, tInflight := seedDedicatedLarkConv(t, sp, h, "oc_stop_inflight", larkOwner)
	thread := conv.threadOf("")
	pane := f.add("ws-stop-busy", "label", "larkx-stop-busy", "codex", t.TempDir())

	sp.mu.Lock()
	tInflight.Status = "delivered"
	tQueued, th := sp.prepareTriggerLocked(larkSource, thread, "owner", "刚排队的请求", "om_stop_q", "", "")
	tQueued.Status = "queued"
	tQueued.WaitForConvWorker = true
	tQueued.Targets = []string{"larkx-stop-busy"}
	tQueued.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	sp.publishTriggerLocked(tQueued, th)

	w := &Worker{
		Name: "larkx-stop-busy", Kind: "codex", Thread: thread, Conv: conv.ID, OwnerSession: true,
		Status: "working", PaneID: pane, WorkspaceID: "ws-stop-busy",
		ConvTrigger: tInflight.ID, CreatedAt: now.Add(-time.Minute),
	}
	sp.st.Workers[w.Name] = w
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	if err := srv.stopWorkerGeneration(context.Background(), w.Name, true, w.CreatedAt); err != nil {
		t.Fatalf("stopWorkerGeneration: %v", err)
	}

	findCard := func(trigID string) *Entry {
		for _, e := range sp.st.Entries {
			if e != nil && e.Role == "collie" && e.RetryTrigger == trigID {
				return e
			}
		}
		return nil
	}

	sp.mu.Lock()
	eInflight := findCard(tInflight.ID)
	eQueued := findCard(tQueued.ID)
	sp.mu.Unlock()
	if eInflight == nil || !strings.Contains(eInflight.Text, "已停止") {
		t.Fatalf("in-flight conv trigger was silently dropped on stop: %+v", eInflight)
	}
	if eQueued == nil || !strings.Contains(eQueued.Text, "已停止") {
		t.Fatalf("queued conv trigger was silently dropped on stop: %+v", eQueued)
	}

	// Reconciling on restart must NOT clear the newly emitted stop-before-reply cards.
	sp.reconcileStaleConvErrors()
	sp.mu.Lock()
	if eInflight.RetryTrigger != tInflight.ID || eQueued.RetryTrigger != tQueued.ID {
		sp.mu.Unlock()
		t.Fatalf("reconcile cleared unhandled stop-interrupted cards: inflight=%q queued=%q", eInflight.RetryTrigger, eQueued.RetryTrigger)
	}
	sp.mu.Unlock()

	// Retrying the interrupted trigger must succeed (202) and clear its card button.
	body, _ := json.Marshal(map[string]string{
		"trigger_id": tInflight.ID, "worker": w.Name, "channel_id": "backup1",
	})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry of stop-interrupted trigger failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if eInflight.RetryTrigger != "" {
		t.Fatalf("retrying stop-interrupted trigger did not clear its card button: %q", eInflight.RetryTrigger)
	}
}

func TestConvRetryExecutedOwnerConfirmSaysAlreadyDoneAndClears(t *testing.T) {
	runCase := func(t *testing.T, legacyPreUpgrade bool) {
		sp, h, srv := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_done", larkOwner)
		confirm := ownerConfirm{
			ID: "o_confirm_done", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_target_group", "text": "test message"},
			At:   now.Add(-2 * time.Minute), Approved: true,
		}
		if !legacyPreUpgrade {
			h.store.update(conv.ID, func(c *InboxConv) {
				c.setAsk("", func(a *ConvAsk) {
					a.Confirms = []ownerConfirm{confirm}
				})
			})
			scope := &extCallerScope{OwnerThread: conv.threadOf(""), OwnerRequest: trig.ID, OwnerTurn: true}
			if _, err := h.takeOwnerConfirm(larkxID, "send_message", confirm.ID, scope); err != nil {
				t.Fatalf("takeOwnerConfirm: %v", err)
			}
		}

		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{confirm}
		w := &Worker{
			Name: "larkx-confirm-me", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", RuntimeError: true, LastError: "找不到会话记录", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		sp.notifyConvErrorLocked(w, trig.ID, "没取到专属助手的回答")
		e1 := sp.st.Entries[len(sp.st.Entries)-1]
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]string{
			"trigger_id": trig.ID, "worker": w.Name, "channel_id": "default",
		})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusConflict {
			t.Fatalf("status=%d body=%s, want 409", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "已经办过了") {
			t.Fatalf("body=%s, want message saying 已经办过了", rec.Body.String())
		}

		sp.mu.Lock()
		if trig.Status == "queued" || trig.ConvChannel != nil {
			sp.mu.Unlock()
			t.Fatalf("executed confirm trigger must NOT be requeued: status=%q ch=%+v", trig.Status, trig.ConvChannel)
		}
		if w.RuntimeError || w.LastFailedTrigger != "" || w.LastError != "" {
			sp.mu.Unlock()
			t.Fatalf("worker error must be cleared on already-done retry: %+v", w)
		}
		if e1.RetryTrigger != "" {
			sp.mu.Unlock()
			t.Fatalf("card retry_trigger must be cleared on already-done retry: %q", e1.RetryTrigger)
		}
		sp.mu.Unlock()
	}

	t.Run("recorded execution", func(t *testing.T) { runCase(t, false) })
	t.Run("legacy pre-upgrade consumed confirm", func(t *testing.T) { runCase(t, true) })

	t.Run("unexecuted confirm still retries", func(t *testing.T) {
		sp, h, srv := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_pending", larkOwner)
		confirm := ownerConfirm{
			ID: "o_still_pending", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_target_group", "text": "未执行"},
			At:   now.Add(-2 * time.Minute), Approved: true,
		}
		h.store.update(conv.ID, func(c *InboxConv) {
			c.setAsk("", func(a *ConvAsk) {
				a.Confirms = []ownerConfirm{confirm}
			})
		})

		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{confirm}
		w := &Worker{
			Name: "larkx-confirm-pending-me", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", RuntimeError: true, LastError: "429 quota", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]string{
			"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1",
		})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("unexecuted confirm must still retry: status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("canceled confirm is not misclassified as executed", func(t *testing.T) {
		sp, h, _ := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_canceled", larkOwner)
		confirm := ownerConfirm{
			ID: "o_canceled", Ext: larkxID, Action: "send_message",
			At: now.Add(-2 * time.Minute), Approved: true,
		}
		h.store.update(conv.ID, func(c *InboxConv) {
			c.setAsk("", func(a *ConvAsk) {
				a.Confirms = []ownerConfirm{confirm}
				a.settleOwnerConfirms(false, "", "取消，别发", now, map[string]string{})
			})
		})
		freshConv, _ := h.store.conv(conv.ID)
		sp.mu.Lock()
		trig.OwnerApproved = []ownerConfirm{confirm}
		allExec, anyExec, _ := sp.ownerConfirmExecutionStateLocked(freshConv, "", trig)
		sp.mu.Unlock()
		if allExec || anyExec {
			t.Fatalf("owner-canceled confirm was misclassified as executed: all=%v any=%v", allExec, anyExec)
		}
	})

	t.Run("partial multi-confirm strips executed call and retries remaining", func(t *testing.T) {
		sp, h, srv := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_partial", larkOwner)
		c1 := ownerConfirm{ID: "o_part_1", Ext: larkxID, Action: "send_message", Args: map[string]any{"chat": "g1", "text": "one"}, At: now.Add(-2 * time.Minute), Approved: true}
		c2 := ownerConfirm{ID: "o_part_2", Ext: larkxID, Action: "send_message", Args: map[string]any{"chat": "g2", "text": "two"}, At: now.Add(-2 * time.Minute), Approved: true}
		h.store.update(conv.ID, func(c *InboxConv) {
			c.setAsk("", func(a *ConvAsk) {
				a.Confirms = []ownerConfirm{c1, c2}
			})
		})
		scope := &extCallerScope{OwnerThread: conv.threadOf(""), OwnerRequest: trig.ID, OwnerTurn: true}
		if _, err := h.takeOwnerConfirm(larkxID, "send_message", c1.ID, scope); err != nil {
			t.Fatalf("takeOwnerConfirm c1: %v", err)
		}

		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{c1, c2}
		w := &Worker{
			Name: "larkx-partial-me", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", RuntimeError: true, LastError: "429", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]string{
			"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1",
		})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("partial confirm must still retry remaining call: status=%d body=%s", rec.Code, rec.Body.String())
		}

		sp.mu.Lock()
		defer sp.mu.Unlock()
		if len(trig.OwnerApproved) != 1 || trig.OwnerApproved[0].ID != c2.ID {
			t.Fatalf("expected only unexecuted confirm %q on retried trigger, got %+v", c2.ID, trig.OwnerApproved)
		}
	})
}

func TestConvRetryAlreadyAnsweredClearsStaleError(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_already_ans", larkOwner)
	out := &OutboxItem{Ref: "ans-1", Conv: conv.ID, Kind: extproto.KindAnswer, Text: "已回答", Trigger: trig.ID, State: extproto.DeliverySent, At: now, DoneAt: now}
	if err := h.saveThreadReply(out, conv.threadOf(""), true); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	trig.Status = "delivered"
	w := &Worker{
		Name: "larkx-ans-me", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "旧错误", LastFailedTrigger: trig.ID, CreatedAt: now,
	}
	sp.st.Workers[w.Name] = w
	sp.notifyConvErrorLocked(w, trig.ID, "旧错误卡片")
	e1 := sp.st.Entries[len(sp.st.Entries)-1]
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	body, _ := json.Marshal(map[string]string{
		"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1",
	})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if w.RuntimeError || w.LastFailedTrigger != "" || e1.RetryTrigger != "" {
		t.Fatalf("already-answered 409 did not clear stale state: worker=%+v entry=%q", w, e1.RetryTrigger)
	}
}

func TestReconcileStaleConvErrorsLegacyPreUpgradeData(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// (a) Legacy executed confirm + DB-only aged card.
	convExec, tExec := seedDedicatedLarkConv(t, sp, h, "oc_leg_exec", larkOwner)
	// (b) Legacy already-answered trigger.
	convAns, tAns := seedDedicatedLarkConv(t, sp, h, "oc_leg_ans", larkOwner)
	out := &OutboxItem{Ref: "leg-ans-1", Conv: convAns.ID, Kind: extproto.KindAnswer, Text: "已答", Trigger: tAns.ID, State: extproto.DeliverySent, At: now, DoneAt: now}
	if err := h.saveThreadReply(out, convAns.threadOf(""), true); err != nil {
		t.Fatal(err)
	}
	// (c) Legacy already-stopped worker whose old card still has RetryTrigger.
	convStop, tStop := seedDedicatedLarkConv(t, sp, h, "oc_leg_stop", larkOwner)
	// (d) Legacy superseded error (newer trigger already delivered).
	convSup, tSupOld := seedDedicatedLarkConv(t, sp, h, "oc_leg_sup", larkOwner)
	// (e) Negative controls: genuine unhandled failures (live, ended hard-quota, launch failure).
	convLive, tLive := seedDedicatedLarkConv(t, sp, h, "oc_leg_live", larkOwner)
	convHQ, tHQ := seedDedicatedLarkConv(t, sp, h, "oc_leg_hq", larkOwner)
	convStart, tStart := seedDedicatedLarkConv(t, sp, h, "oc_leg_start", larkOwner)

	sp.mu.Lock()
	tExec.Status = "delivered"
	tExec.OwnerApproved = []ownerConfirm{{
		ID: "o_leg_consumed", Ext: larkxID, Action: "send_message",
		At: now.Add(-10 * time.Minute), Approved: true,
	}}
	wExec := &Worker{
		Name: "larkx-leg-exec", Kind: "codex", Thread: convExec.threadOf(""), Conv: convExec.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "找不到会话记录", LastFailedTrigger: tExec.ID, CreatedAt: now,
	}
	sp.st.Workers[wExec.Name] = wExec
	sp.notifyConvErrorLocked(wExec, tExec.ID, "exec card in memory")
	eExecMem := sp.st.Entries[len(sp.st.Entries)-1]
	// Insert an aged DB-only card (not in sp.st.Entries) for the same trigger.
	agedEntry := Entry{
		ID: "e900001", Role: "collie", Thread: mainThread, Text: "aged exec card",
		Ref: wExec.Name, Tone: "error", RetryTrigger: tExec.ID, RetryExt: larkxID, RetryConv: convExec.ID, At: now.Add(-time.Hour),
	}
	agedJSON, _ := json.Marshal(agedEntry)
	if _, err := sp.db.Exec(`INSERT INTO entries(id,n,at,thread,data,topic_key) VALUES(?,?,?,?,?,?)`,
		agedEntry.ID, idNum(agedEntry.ID), agedEntry.At.UnixNano(), mainThread, string(agedJSON), ""); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}

	tAns.Status = "delivered"
	wAns := &Worker{
		Name: "larkx-leg-ans", Kind: "claude", Thread: convAns.threadOf(""), Conv: convAns.ID, OwnerSession: true,
		Status: "error", Ended: true, RuntimeError: true, LastError: "429", LastFailedTrigger: tAns.ID, CreatedAt: now,
	}
	sp.st.Workers[wAns.Name] = wAns
	sp.notifyConvErrorLocked(wAns, tAns.ID, "ans card")
	eAns := sp.st.Entries[len(sp.st.Entries)-1]

	tStop.Status = "delivered"
	wStop := &Worker{
		Name: "larkx-leg-stop", Kind: "codex", Thread: convStop.threadOf(""), Conv: convStop.ID, OwnerSession: true,
		Status: "gone", Ended: true, Stopped: true, CreatedAt: now,
	}
	sp.st.Workers[wStop.Name] = wStop
	sp.notifyConvErrorLocked(wStop, tStop.ID, "stopped card")
	eStop := sp.st.Entries[len(sp.st.Entries)-1]

	tSupOld.Status = "delivered"
	tSupNew, thSup := sp.prepareTriggerLocked(larkSource, convSup.threadOf(""), "owner", "后续正常消息", "om_sup_new", "", "")
	tSupNew.Status = "delivered"
	tSupNew.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	sp.publishTriggerLocked(tSupNew, thSup)
	wSup := &Worker{
		Name: "larkx-leg-sup", Kind: "codex", Thread: convSup.threadOf(""), Conv: convSup.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "旧错", LastFailedTrigger: tSupOld.ID, CreatedAt: now.Add(-time.Minute),
	}
	sp.st.Workers[wSup.Name] = wSup
	sp.notifyConvErrorLocked(wSup, tSupOld.ID, "superseded card")
	eSup := sp.st.Entries[len(sp.st.Entries)-1]

	// Negative controls
	tLive.Status = "delivered"
	wLive := &Worker{
		Name: "larkx-leg-live", Kind: "codex", Thread: convLive.threadOf(""), Conv: convLive.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "真失败", LastFailedTrigger: tLive.ID, CreatedAt: now,
	}
	sp.st.Workers[wLive.Name] = wLive
	sp.notifyConvErrorLocked(wLive, tLive.ID, "live real error")
	eLive := sp.st.Entries[len(sp.st.Entries)-1]

	tHQ.Status = "delivered"
	wHQ := &Worker{
		Name: "larkx-leg-hq", Kind: "claude", Thread: convHQ.threadOf(""), Conv: convHQ.ID, OwnerSession: true,
		Status: "error", Ended: true, RuntimeError: true, LastError: "额度耗尽", LastFailedTrigger: tHQ.ID, CreatedAt: now,
	}
	sp.st.Workers[wHQ.Name] = wHQ
	sp.notifyConvErrorLocked(wHQ, tHQ.ID, "hq real error")
	eHQ := sp.st.Entries[len(sp.st.Entries)-1]

	tStart.Status = "failed"
	eStart := sp.addEntryLocked("event", mainThread, "启动失败", tStart.ID, "error")
	eStart.RetryTrigger = tStart.ID
	eStart.RetryExt = larkxID
	eStart.RetryConv = convStart.ID

	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	sp.reconcileStaleConvErrors()

	sp.mu.Lock()
	// Stale ones MUST be cleared:
	if wExec.RuntimeError || wExec.LastFailedTrigger != "" || eExecMem.RetryTrigger != "" {
		sp.mu.Unlock()
		t.Fatalf("legacy executed confirm not reconciled: worker=%+v entry=%q", wExec, eExecMem.RetryTrigger)
	}
	if wAns.RuntimeError || wAns.LastFailedTrigger != "" || eAns.RetryTrigger != "" {
		sp.mu.Unlock()
		t.Fatalf("legacy answered error not reconciled: worker=%+v entry=%q", wAns, eAns.RetryTrigger)
	}
	if eStop.RetryTrigger != "" {
		sp.mu.Unlock()
		t.Fatalf("legacy stopped worker card not reconciled: %q", eStop.RetryTrigger)
	}
	if wSup.RuntimeError || wSup.LastFailedTrigger != "" || eSup.RetryTrigger != "" {
		sp.mu.Unlock()
		t.Fatalf("legacy superseded error not reconciled: worker=%+v entry=%q", wSup, eSup.RetryTrigger)
	}
	// Genuine unhandled failures MUST be preserved:
	if !wLive.RuntimeError || wLive.LastFailedTrigger != tLive.ID || eLive.RetryTrigger != tLive.ID {
		sp.mu.Unlock()
		t.Fatalf("genuine live failure was wrongly cleared: worker=%+v entry=%q", wLive, eLive.RetryTrigger)
	}
	if !wHQ.RuntimeError || wHQ.LastFailedTrigger != tHQ.ID || eHQ.RetryTrigger != tHQ.ID {
		sp.mu.Unlock()
		t.Fatalf("genuine hard-quota failure was wrongly cleared: worker=%+v entry=%q", wHQ, eHQ.RetryTrigger)
	}
	if eStart.RetryTrigger != tStart.ID {
		sp.mu.Unlock()
		t.Fatalf("genuine launch failure was wrongly cleared: entry=%q", eStart.RetryTrigger)
	}
	sp.mu.Unlock()

	// Aged DB-only card must also be cleared in SQLite.
	if got := loadEntryRetryTriggerFromDB(t, sp, agedEntry.ID); got != "" {
		t.Fatalf("aged db-only entry %s still has retry_trigger=%q", agedEntry.ID, got)
	}
}
