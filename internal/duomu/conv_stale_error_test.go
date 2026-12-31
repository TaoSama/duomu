package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"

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

func TestConvLaunchClearsOnlySameTriggerAndPreservesUnrelatedFailures(t *testing.T) {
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

	// Launching a healthy worker for a DIFFERENT trigger t2 must NOT clear t1's real failure.
	h.clearConvLaunchFailureStateLocked(nextOwner, conv.ID, t2)
	if !prevOwner.RuntimeError || prevOwner.LastFailedTrigger != t1.ID || eOwner.RetryTrigger != t1.ID {
		sp.mu.Unlock()
		t.Fatalf("launching healthy worker for t2 wrongly cleared t1 failure: worker=%+v entry=%q", prevOwner, eOwner.RetryTrigger)
	}

	// Launching for the SAME trigger t1 MUST clear t1's failure without touching otherScope.
	h.clearConvLaunchFailureStateLocked(nextOwner, conv.ID, t1)
	sp.mu.Unlock()

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if prevOwner.RuntimeError || prevOwner.LastError != "" || prevOwner.LastFailedTrigger != "" {
		t.Fatalf("same-trigger launch did not clear previous worker error: %+v", prevOwner)
	}
	if eOwner.RetryTrigger != "" {
		t.Fatalf("same-trigger launch did not clear card retry_trigger=%q", eOwner.RetryTrigger)
	}
	if !otherScope.RuntimeError || otherScope.LastFailedTrigger != tOther.ID || eOther.RetryTrigger != tOther.ID {
		t.Fatalf("different OwnerSession failure was wrongly cleared: worker=%+v entry=%q", otherScope, eOther.RetryTrigger)
	}
}

func TestConvSuccessReplyClearsOnlyMatchingTriggerAndPreservesUnrelatedFailure(t *testing.T) {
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

	// Suppose t1 failed earlier (still unhandled!) while t2 is now running and succeeds.
	f.worker.OwnerSession = true
	f.worker.RuntimeError = true
	f.worker.LastError = "找不到会话记录"
	f.worker.LastFailedTrigger = t1.ID
	f.worker.ConvTrigger = t2.ID

	oldEnded := &Worker{
		Name: "larkx-old-hq-me", Kind: "claude", Thread: f.worker.Thread, Conv: f.worker.Conv, OwnerSession: true,
		Status: "error", Ended: true, RuntimeError: true, LastError: "额度耗尽", LastFailedTrigger: t1.ID, CreatedAt: now.Add(-time.Hour),
	}
	f.sp.st.Workers[oldEnded.Name] = oldEnded
	f.sp.notifyConvErrorLocked(f.worker, t1.ID, "t1 真实未处理失败")
	e1 := f.sp.st.Entries[len(f.sp.st.Entries)-1]
	f.sp.notifyConvErrorLocked(f.worker, t2.ID, "t2 旧卡片")
	e2 := f.sp.st.Entries[len(f.sp.st.Entries)-1]
	f.sp.mu.Unlock()

	f.pane.status, f.worker.Status = "done", "done"
	appendLog(t, rollout, `{"type":"event_msg","payload":{"type":"task_started","turn_id":"1"}}`+"\n")
	appendCodexUserPrompt(t, rollout, f.sp.deliveryPrompt(f.worker.Name, "duomu", []*Trigger{t2}, larkDelivery{actor: larkOwner, mode: larkOwner}, false, 0))
	appendCodexAssistant(t, rollout, "正常答复好了。")
	appendLog(t, rollout, `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1"}}`+"\n")

	f.sp.workerSettled(context.Background(), f.worker, false)

	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	// t2 itself got a confirmed reply -> t2's card MUST clear.
	if e2.RetryTrigger != "" {
		t.Fatalf("succeeded trigger t2 card still has retry_trigger=%q", e2.RetryTrigger)
	}
	// t1 NEVER got a reply -> t1's failure & card MUST be preserved!
	if !f.worker.RuntimeError || f.worker.LastFailedTrigger != t1.ID {
		t.Fatalf("unrelated t1 failure on worker was wrongly cleared by t2 success: %+v", f.worker)
	}
	if !oldEnded.RuntimeError || oldEnded.LastFailedTrigger != t1.ID {
		t.Fatalf("unrelated t1 failure on ended worker was wrongly cleared by t2 success: %+v", oldEnded)
	}
	if e1.RetryTrigger != t1.ID {
		t.Fatalf("unrelated t1 error card was wrongly cleared by t2 success: got %q want %q", e1.RetryTrigger, t1.ID)
	}
}

func TestConvDeliveryClearsOnlyMatchingNonTimerTrigger(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, t1 := seedDedicatedLarkConv(t, sp, h, "oc_deliv_clear", larkOwner)
	thread := conv.threadOf("")
	sp.mu.Lock()
	t1.Status = "delivered"
	w := &Worker{
		Name: "larkx-deliv", Kind: "codex", Thread: thread, Conv: conv.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "找不到会话记录", LastFailedTrigger: t1.ID, CreatedAt: now,
	}
	sp.st.Workers[w.Name] = w
	sp.notifyConvErrorLocked(w, t1.ID, "t1 真实错误")
	e1 := sp.st.Entries[len(sp.st.Entries)-1]

	// 1. Timer trigger delivered to w must NOT clear t1's failure.
	tTimer, thT := sp.prepareTriggerLocked("timer", thread, "timer", "定时检查", "", "", "")
	tTimer.Targets = []string{w.Name}
	sp.publishTriggerLocked(tTimer, thT)
	sp.finishDeliveryLocked(w.Name, []*Trigger{tTimer}, false, "")
	if e1.RetryTrigger != t1.ID || !w.RuntimeError || w.LastFailedTrigger != t1.ID {
		sp.mu.Unlock()
		t.Fatalf("timer delivery wrongly cleared t1 failure: worker=%+v entry=%q", w, e1.RetryTrigger)
	}

	// 2. Clean delivery of a DIFFERENT request t2 must NOT clear t1's failure.
	t2, th2 := sp.prepareTriggerLocked(larkSource, thread, "owner", "另一条新消息", "om_new_deliv", "", "")
	t2.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	t2.Targets = []string{w.Name}
	sp.publishTriggerLocked(t2, th2)
	sp.finishDeliveryLocked(w.Name, []*Trigger{t2}, false, "")
	if e1.RetryTrigger != t1.ID || !w.RuntimeError || w.LastFailedTrigger != t1.ID {
		sp.mu.Unlock()
		t.Fatalf("delivery of t2 wrongly cleared t1 failure: worker=%+v entry=%q", w, e1.RetryTrigger)
	}

	// 3. Failed delivery of t1 itself must NOT clear t1's failure.
	t1.Status = "queued"
	t1.Targets = []string{w.Name}
	sp.finishDeliveryLocked(w.Name, []*Trigger{t1}, false, "send failed")
	if e1.RetryTrigger != t1.ID || !w.RuntimeError {
		sp.mu.Unlock()
		t.Fatalf("failed delivery of t1 wrongly cleared error: worker=%+v entry=%q", w, e1.RetryTrigger)
	}

	// 4. Clean delivery of t1 ITSELF clears t1's stale error and card.
	t1.Status = "queued"
	t1.Targets = []string{w.Name}
	sp.finishDeliveryLocked(w.Name, []*Trigger{t1}, false, "")
	sp.mu.Unlock()

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if w.RuntimeError || w.LastFailedTrigger != "" || w.LastError != "" {
		t.Fatalf("clean delivery of t1 did not clear worker error: %+v", w)
	}
	if e1.RetryTrigger != "" {
		t.Fatalf("clean delivery of t1 did not clear card retry_trigger=%q", e1.RetryTrigger)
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

func TestConvStopWorkerNotifiesPendingExternalRequestsAndSkipsTimers(t *testing.T) {
	f := newFakeHerdr(t)
	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online = true
	hrd.local.Agents = []string{"codex"}
	hrd.local.conn.dial = f.dial
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, tInflight := seedDedicatedLarkConv(t, sp, h, "oc_stop_inflight", larkOwner)
	h.store.update(conv.ID, func(c *InboxConv) { c.Name = "Self Chat" })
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

	// A queued timer trigger targeted at this worker MUST NOT emit a stop-before-reply card.
	tTimer, thTimer := sp.prepareTriggerLocked("timer", thread, "timer", "定时提醒", "", "", "")
	tTimer.Status = "queued"
	tTimer.Targets = []string{"larkx-stop-busy"}
	sp.publishTriggerLocked(tTimer, thTimer)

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
	eTimer := findCard(tTimer.ID)
	sp.mu.Unlock()

	wantText := "「Self Chat」在回复前已停止，这条请求未发回外部会话。"
	if eInflight == nil || eInflight.Text != wantText || strings.Contains(eInflight.Text, w.Name) {
		t.Fatalf("in-flight stop card unexpected: %+v (want exact %q)", eInflight, wantText)
	}
	if eQueued == nil || eQueued.Text != wantText {
		t.Fatalf("queued stop card unexpected: %+v (want exact %q)", eQueued, wantText)
	}
	if eTimer != nil {
		t.Fatalf("timer trigger wrongly emitted stop-before-reply card: %+v", eTimer)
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

func TestConvRetryOwnerConfirmThreeStatesAndMultiStep(t *testing.T) {
	t.Run("confirmed succeeded says already done and clears", func(t *testing.T) {
		sp, h, srv := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_done", larkOwner)
		confirm := ownerConfirm{
			ID: "o_confirm_done", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_target_group", "text": "test message"},
			At:   now.Add(-2 * time.Minute), Approved: true,
		}
		h.store.update(conv.ID, func(c *InboxConv) {
			c.setAsk("", func(a *ConvAsk) { a.Confirms = []ownerConfirm{confirm} })
		})
		scope := &extCallerScope{OwnerThread: conv.threadOf(""), OwnerRequest: trig.ID, OwnerTurn: true}
		_, claim, err := h.takeOwnerConfirm(larkxID, "send_message", confirm.ID, scope)
		if err != nil {
			t.Fatalf("takeOwnerConfirm: %v", err)
		}
		h.finishOwnerConfirm(claim, ownerConfirmStateSucceeded, "")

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

		body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "default"})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "已经办过了") {
			t.Fatalf("status=%d body=%s, want 409 already done", rec.Code, rec.Body.String())
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if trig.Status == "queued" || w.RuntimeError || w.LastFailedTrigger != "" || e1.RetryTrigger != "" {
			t.Fatalf("succeeded confirm retry did not clear or wrongly requeued: trig=%q worker=%+v entry=%q", trig.Status, w, e1.RetryTrigger)
		}
	})

	t.Run("missing confirm record treated as uncertain and preserves card", func(t *testing.T) {
		sp, h, srv := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_missing", larkOwner)
		confirm := ownerConfirm{
			ID: "o_confirm_evicted", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_target_group", "text": "evicted"},
			At:   now.Add(-2 * time.Minute), Approved: true,
		}
		// Absent from both ask.Confirms (cap 20) and ask.ConfirmStates (cap 64).
		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{confirm}
		w := &Worker{
			Name: "larkx-confirm-miss", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", RuntimeError: true, LastError: "找不到会话记录", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		sp.notifyConvErrorLocked(w, trig.ID, "missing record card")
		e1 := sp.st.Entries[len(sp.st.Entries)-1]
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "default"})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusConflict {
			t.Fatalf("missing record status=%d body=%s, want 409", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "已经办过了") || !strings.Contains(rec.Body.String(), "结果不明") {
			t.Fatalf("missing record must report uncertain, not already-done: body=%s", rec.Body.String())
		}
		sp.mu.Lock()
		if trig.Status == "queued" || !w.RuntimeError || w.LastFailedTrigger != trig.ID || e1.RetryTrigger != trig.ID {
			sp.mu.Unlock()
			t.Fatalf("missing record wrongly cleared or replayed: trig=%q worker=%+v entry=%q", trig.Status, w, e1.RetryTrigger)
		}
		sp.mu.Unlock()

		// Startup reconcile must also preserve missing-record confirm cards.
		sp.reconcileStaleConvErrors()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if !w.RuntimeError || e1.RetryTrigger != trig.ID {
			t.Fatalf("reconcile wrongly cleared missing-record confirm: worker=%+v entry=%q", w, e1.RetryTrigger)
		}
	})

	t.Run("mixed succeeded and canceled does not say already done and blocks manual and auto retry", func(t *testing.T) {
		sp, h, srv := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_mix_cancel", larkOwner)
		putLarkActionConv(t, sp, h, InboxConv{ID: convID(larkxID, "gm1"), Ext: larkxID, Chat: "gm1", Name: "一群", Kind: chatGroup})
		putLarkActionConv(t, sp, h, InboxConv{ID: convID(larkxID, "gm2"), Ext: larkxID, Chat: "gm2", Name: "二群", Kind: chatGroup})
		c1 := ownerConfirm{ID: "o_mix_ok", Ext: larkxID, Action: "send_message", Args: map[string]any{"chat": "gm1", "text": "one"}, At: now.Add(-2 * time.Minute), Approved: true}
		c2 := ownerConfirm{ID: "o_mix_cancel", Ext: larkxID, Action: "send_message", Args: map[string]any{"chat": "gm2", "text": "two"}, At: now.Add(-2 * time.Minute), Approved: true}
		h.store.update(conv.ID, func(c *InboxConv) {
			c.setAsk("", func(a *ConvAsk) {
				a.ConfirmStates = []ownerConfirmState{
					{ID: c1.ID, State: ownerConfirmStateSucceeded, At: now},
					{ID: c2.ID, State: ownerConfirmStateCanceled, At: now},
				}
			})
		})

		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{c1, c2}
		w := &Worker{
			Name: "larkx-mix-cancel", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", RuntimeError: true, LastError: "503", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		sp.notifyConvErrorLocked(w, trig.ID, "mixed cancel card")
		e1 := sp.st.Entries[len(sp.st.Entries)-1]
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1"})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusConflict {
			t.Fatalf("mixed succeeded+canceled status=%d body=%s, want 409", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "已经办过了") {
			t.Fatalf("mixed succeeded+canceled wrongly said already done: %s", rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "已办") || !strings.Contains(rec.Body.String(), "已取消") {
			t.Fatalf("mixed succeeded+canceled missing itemized status: %s", rec.Body.String())
		}

		sp.mu.Lock()
		defer sp.mu.Unlock()
		if trig.Status == "queued" {
			t.Fatalf("mixed succeeded+canceled must not requeue manually")
		}
		if _, ok := sp.tryAutoFallbackConvLocked(w, conv.ID, trig, routerTargetRef{Kind: "codex"}, "HTTP 503"); ok {
			t.Fatalf("mixed succeeded+canceled must not auto-fallback requeue")
		}
		if !w.RuntimeError || e1.RetryTrigger != trig.ID {
			t.Fatalf("mixed succeeded+canceled wrongly cleared card/worker: worker=%+v entry=%q", w, e1.RetryTrigger)
		}
	})

	t.Run("all canceled or all expired blocks manual and auto retry with itemized explanation", func(t *testing.T) {
		for _, mode := range []string{"canceled", "expired"} {
			t.Run(mode, func(t *testing.T) {
				sp, h, srv := newConvRetryTestEnv(t)
				now := time.Now()
				sp.nowFn = func() time.Time { return now }

				conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_all_"+mode, larkOwner)
				c := ownerConfirm{
					ID: "o_all_" + mode, Ext: larkxID, Action: "send_message",
					Args: map[string]any{"chat": "oc_target_group", "text": mode},
					At:   now.Add(-2 * time.Minute), Approved: true,
				}
				if mode == "expired" {
					c.At = now.Add(-(ownerConfirmKeep + time.Minute))
					h.store.update(conv.ID, func(ic *InboxConv) {
						ic.setAsk("", func(a *ConvAsk) { a.Confirms = []ownerConfirm{c} })
					})
				} else {
					h.store.update(conv.ID, func(ic *InboxConv) {
						ic.setAsk("", func(a *ConvAsk) {
							a.ConfirmStates = []ownerConfirmState{{ID: c.ID, State: ownerConfirmStateCanceled, At: now}}
						})
					})
				}

				sp.mu.Lock()
				trig.Status = "delivered"
				trig.OwnerApproved = []ownerConfirm{c}
				w := &Worker{
					Name: "larkx-all-" + mode, Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
					Status: "idle", RuntimeError: true, LastError: "503", LastFailedTrigger: trig.ID, CreatedAt: now,
				}
				sp.st.Workers[w.Name] = w
				if err := sp.flushLocked(); err != nil {
					sp.mu.Unlock()
					t.Fatal(err)
				}
				sp.mu.Unlock()

				body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1"})
				rec := httptest.NewRecorder()
				srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
				if rec.Code != http.StatusConflict {
					t.Fatalf("all-%s status=%d body=%s, want 409", mode, rec.Code, rec.Body.String())
				}
				wantTag := "已取消"
				if mode == "expired" {
					wantTag = "已过期"
				}
				if !strings.Contains(rec.Body.String(), wantTag) || strings.Contains(rec.Body.String(), "已经办过了") {
					t.Fatalf("all-%s body=%s, want %q and not already-done", mode, rec.Body.String(), wantTag)
				}

				sp.mu.Lock()
				defer sp.mu.Unlock()
				if trig.Status == "queued" {
					t.Fatalf("all-%s must not requeue manually", mode)
				}
				if _, ok := sp.tryAutoFallbackConvLocked(w, conv.ID, trig, routerTargetRef{Kind: "codex"}, "HTTP 503"); ok {
					t.Fatalf("all-%s must not auto-fallback requeue", mode)
				}
			})
		}
	})

	t.Run("definite not-sent failure restores confirm so retry succeeds", func(t *testing.T) {
		sp, h, srv := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_restore", larkOwner)
		confirm := ownerConfirm{
			ID: "o_not_sent", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_target_group", "text": "未发出"},
			At:   now.Add(-2 * time.Minute), Approved: true,
		}
		h.store.update(conv.ID, func(c *InboxConv) {
			c.setAsk("", func(a *ConvAsk) { a.Confirms = []ownerConfirm{confirm} })
		})
		scope := &extCallerScope{OwnerThread: conv.threadOf(""), OwnerRequest: trig.ID, OwnerTurn: true}
		_, claim, err := h.takeOwnerConfirm(larkxID, "send_message", confirm.ID, scope)
		if err != nil {
			t.Fatalf("takeOwnerConfirm: %v", err)
		}
		if !ownerConfirmErrIsDefiniteNotSent(extproto.Errorf("cannot_send", "飞书未连接")) {
			t.Fatal("cannot_send should be classified as definite not-sent")
		}
		h.restoreOwnerConfirm(claim)

		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{confirm}
		w := &Worker{
			Name: "larkx-restore-me", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", RuntimeError: true, LastError: "cannot_send", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1"})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("restored confirm must allow retry: status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("claimed or uncertain confirm blocks replay and preserves red card", func(t *testing.T) {
		for _, state := range []string{ownerConfirmStateClaimed, ownerConfirmStateUncertain} {
			t.Run(state, func(t *testing.T) {
				sp, h, srv := newConvRetryTestEnv(t)
				now := time.Now()
				sp.nowFn = func() time.Time { return now }

				conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_"+state, larkOwner)
				confirm := ownerConfirm{
					ID: "o_" + state, Ext: larkxID, Action: "send_message",
					Args: map[string]any{"chat": "oc_target_group", "text": "可能发出"},
					At:   now.Add(-2 * time.Minute), Approved: true,
				}
				h.store.update(conv.ID, func(c *InboxConv) {
					c.setAsk("", func(a *ConvAsk) { a.Confirms = []ownerConfirm{confirm} })
				})
				scope := &extCallerScope{OwnerThread: conv.threadOf(""), OwnerRequest: trig.ID, OwnerTurn: true}
				_, claim, err := h.takeOwnerConfirm(larkxID, "send_message", confirm.ID, scope)
				if err != nil {
					t.Fatalf("takeOwnerConfirm: %v", err)
				}
				if state == ownerConfirmStateUncertain {
					if ownerConfirmErrIsDefiniteNotSent(errors.New("i/o timeout")) {
						t.Fatal("timeout must not be definite not-sent")
					}
					h.finishOwnerConfirm(claim, ownerConfirmStateUncertain, "timeout")
				}

				sp.mu.Lock()
				trig.Status = "delivered"
				trig.OwnerApproved = []ownerConfirm{confirm}
				w := &Worker{
					Name: "larkx-uncertain-me", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
					Status: "idle", RuntimeError: true, LastError: "timeout", LastFailedTrigger: trig.ID, CreatedAt: now,
				}
				sp.st.Workers[w.Name] = w
				sp.notifyConvErrorLocked(w, trig.ID, "结果不明卡片")
				e1 := sp.st.Entries[len(sp.st.Entries)-1]
				if err := sp.flushLocked(); err != nil {
					sp.mu.Unlock()
					t.Fatal(err)
				}
				sp.mu.Unlock()

				body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1"})
				rec := httptest.NewRecorder()
				srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
				if rec.Code != http.StatusConflict {
					t.Fatalf("status=%d body=%s, want 409", rec.Code, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), "结果不明") || strings.Contains(rec.Body.String(), "已经办过了") {
					t.Fatalf("body=%s, want 结果不明 (not 已经办过了)", rec.Body.String())
				}

				// Must NOT replay AND must KEEP the red card and worker error so the user can check!
				sp.mu.Lock()
				defer sp.mu.Unlock()
				if trig.Status == "queued" {
					t.Fatalf("uncertain confirm must NEVER be replayed")
				}
				if !w.RuntimeError || w.LastFailedTrigger != trig.ID || e1.RetryTrigger != trig.ID {
					t.Fatalf("uncertain confirm wrongly cleared card/worker: worker=%+v entry=%q", w, e1.RetryTrigger)
				}
			})
		}
	})

	t.Run("multi-step confirm reports succeeded uncertain pending per item and only retries pending", func(t *testing.T) {
		sp, h, srv := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_multi", larkOwner)
		putLarkActionConv(t, sp, h, InboxConv{ID: convID(larkxID, "g1"), Ext: larkxID, Chat: "g1", Name: "一群", Kind: chatGroup})
		putLarkActionConv(t, sp, h, InboxConv{ID: convID(larkxID, "g2"), Ext: larkxID, Chat: "g2", Name: "二群", Kind: chatGroup})
		putLarkActionConv(t, sp, h, InboxConv{ID: convID(larkxID, "g3"), Ext: larkxID, Chat: "g3", Name: "三群", Kind: chatGroup})

		c1 := ownerConfirm{ID: "o_m1", Ext: larkxID, Action: "send_message", Args: map[string]any{"chat": "g1", "text": "one"}, At: now.Add(-2 * time.Minute), Approved: true}
		c2 := ownerConfirm{ID: "o_m2", Ext: larkxID, Action: "send_message", Args: map[string]any{"chat": "g2", "text": "two"}, At: now.Add(-2 * time.Minute), Approved: true}
		c3 := ownerConfirm{ID: "o_m3", Ext: larkxID, Action: "send_message", Args: map[string]any{"chat": "g3", "text": "three"}, At: now.Add(-2 * time.Minute), Approved: true}
		h.store.update(conv.ID, func(c *InboxConv) {
			c.setAsk("", func(a *ConvAsk) { a.Confirms = []ownerConfirm{c1, c2, c3} })
		})
		scope := &extCallerScope{OwnerThread: conv.threadOf(""), OwnerRequest: trig.ID, OwnerTurn: true}
		_, claim1, err := h.takeOwnerConfirm(larkxID, "send_message", c1.ID, scope)
		if err != nil {
			t.Fatal(err)
		}
		h.finishOwnerConfirm(claim1, ownerConfirmStateSucceeded, "")
		_, claim2, err := h.takeOwnerConfirm(larkxID, "send_message", c2.ID, scope)
		if err != nil {
			t.Fatal(err)
		}
		h.finishOwnerConfirm(claim2, ownerConfirmStateUncertain, "network drop")

		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{c1, c2, c3}
		w := &Worker{
			Name: "larkx-multi-me", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", RuntimeError: true, LastError: "429", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1"})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("partial multi-step confirm must retry pending call: status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp struct {
			ConfirmItems   []ownerConfirmItemStatus `json:"confirm_items"`
			ConfirmSummary string                   `json:"confirm_summary"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.ConfirmItems) != 3 ||
			resp.ConfirmItems[0].Status != "succeeded" ||
			resp.ConfirmItems[1].Status != "uncertain" ||
			resp.ConfirmItems[2].Status != "pending" {
			t.Fatalf("unexpected confirm_items: %+v", resp.ConfirmItems)
		}
		for _, want := range []string{"已办 1 项", "重试未办 1 项", "不确定 1 项未重放", "一群", "二群", "三群"} {
			if !strings.Contains(resp.ConfirmSummary, want) {
				t.Fatalf("confirm_summary missing %q: %q", want, resp.ConfirmSummary)
			}
		}

		sp.mu.Lock()
		defer sp.mu.Unlock()
		if len(trig.OwnerApproved) != 1 || trig.OwnerApproved[0].ID != c3.ID {
			t.Fatalf("expected ONLY pending %q on retried trigger (never succeeded/uncertain), got %+v", c3.ID, trig.OwnerApproved)
		}
	})

	t.Run("canceled confirm is not misclassified as executed", func(t *testing.T) {
		sp, h, _ := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_confirm_canceled", larkOwner)
		confirm := ownerConfirm{ID: "o_canceled", Ext: larkxID, Action: "send_message", At: now.Add(-2 * time.Minute), Approved: true}
		h.store.update(conv.ID, func(c *InboxConv) {
			c.setAsk("", func(a *ConvAsk) {
				a.Confirms = []ownerConfirm{confirm}
				a.settleOwnerConfirms(false, true, "", "", "取消，别发", now, nil, h.store, nil)
			})
		})
		freshConv, _ := h.store.conv(conv.ID)
		sp.mu.Lock()
		trig.OwnerApproved = []ownerConfirm{confirm}
		plan := sp.ownerConfirmRetryPlanLocked(freshConv, "", trig)
		sp.mu.Unlock()
		if plan.allSucceeded() || plan.Succeeded != 0 || plan.Canceled != 1 {
			t.Fatalf("owner-canceled confirm misclassified: %+v", plan)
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

	body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1"})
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

func TestReconcileStaleConvErrorsSingleConnNoDeadlockAndNoFalseClear(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	// Enforce the exact production single-connection SQLite pool limit (db.go:277).
	sp.db.SetMaxOpenConns(1)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// (a) Aged DB-only card whose trigger is NOT in passes 1-2 (must query sp.db in Pass 3!)
	//     and HAS a confirmed answer in outbox -> must clear without deadlocking!
	convAgedResolved, tAgedResolved := seedDedicatedLarkConv(t, sp, h, "oc_aged_res", larkOwner)
	outAged := &OutboxItem{Ref: "aged-ans-1", Conv: convAgedResolved.ID, Kind: extproto.KindAnswer, Text: "已答", Trigger: tAgedResolved.ID, State: extproto.DeliverySent, At: now, DoneAt: now}
	if err := h.saveThreadReply(outAged, convAgedResolved.threadOf(""), true); err != nil {
		t.Fatal(err)
	}
	// (b) Aged DB-only card whose trigger is genuinely UNRESOLVED -> must stay intact without deadlocking!
	convAgedKeep, tAgedKeep := seedDedicatedLarkConv(t, sp, h, "oc_aged_keep", larkOwner)

	// (c) Provably succeeded confirm -> clears.
	convExec, tExec := seedDedicatedLarkConv(t, sp, h, "oc_leg_exec", larkOwner)
	h.store.update(convExec.ID, func(c *InboxConv) {
		c.setAsk("", func(a *ConvAsk) {
			a.ConfirmStates = []ownerConfirmState{{ID: "o_leg_consumed", State: ownerConfirmStateSucceeded, At: now}}
		})
	})
	// (d) Explicitly manually stopped worker whose card was emitted BEFORE EndedAt -> clears.
	convStop, tStop := seedDedicatedLarkConv(t, sp, h, "oc_leg_stop", larkOwner)
	// (d2) Pre-upgrade stopped worker with unknown StopReason -> MUST NOT clear!
	convUnknownStop, tUnknownStop := seedDedicatedLarkConv(t, sp, h, "oc_leg_stop_unk", larkOwner)
	// (e) Negative control: newer trigger t2 delivered (or healthy new worker created),
	//     but t1 NEVER answered -> MUST NOT clear t1!
	convNewer, tOldUnanswered := seedDedicatedLarkConv(t, sp, h, "oc_leg_newer", larkOwner)
	// (f) Negative control: uncertain confirm -> MUST NOT clear!
	convUnc, tUnc := seedDedicatedLarkConv(t, sp, h, "oc_leg_unc", larkOwner)
	h.store.update(convUnc.ID, func(c *InboxConv) {
		c.setAsk("", func(a *ConvAsk) {
			a.ConfirmStates = []ownerConfirmState{{ID: "o_unc_1", State: ownerConfirmStateUncertain, At: now}}
		})
	})

	insertDBOnlyCard := func(id string, e Entry) {
		raw, _ := json.Marshal(e)
		if _, err := sp.db.Exec(`INSERT INTO entries(id,n,at,thread,data,topic_key) VALUES(?,?,?,?,?,?)`,
			id, idNum(id), e.At.UnixNano(), mainThread, string(raw), ""); err != nil {
			t.Fatal(err)
		}
	}

	sp.mu.Lock()
	insertDBOnlyCard("e900101", Entry{
		ID: "e900101", Role: "collie", Thread: mainThread, Text: "aged resolved",
		Ref: "larkx-aged-res", Tone: "error", RetryTrigger: tAgedResolved.ID, RetryExt: larkxID, RetryConv: convAgedResolved.ID, At: now.Add(-2 * time.Hour),
	})
	insertDBOnlyCard("e900102", Entry{
		ID: "e900102", Role: "collie", Thread: mainThread, Text: "aged unresolved",
		Ref: "larkx-aged-keep", Tone: "error", RetryTrigger: tAgedKeep.ID, RetryExt: larkxID, RetryConv: convAgedKeep.ID, At: now.Add(-2 * time.Hour),
	})

	tExec.Status = "delivered"
	tExec.OwnerApproved = []ownerConfirm{{ID: "o_leg_consumed", Ext: larkxID, Action: "send_message", At: now.Add(-10 * time.Minute), Approved: true}}
	wExec := &Worker{
		Name: "larkx-leg-exec", Kind: "codex", Thread: convExec.threadOf(""), Conv: convExec.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "找不到会话记录", LastFailedTrigger: tExec.ID, CreatedAt: now,
	}
	sp.st.Workers[wExec.Name] = wExec
	sp.notifyConvErrorLocked(wExec, tExec.ID, "exec card")
	eExec := sp.st.Entries[len(sp.st.Entries)-1]

	tStop.Status = "delivered"
	wStop := &Worker{
		Name: "larkx-leg-stop", Kind: "codex", Thread: convStop.threadOf(""), Conv: convStop.ID, OwnerSession: true,
		Status: "gone", Ended: true, Stopped: true, StopReason: workerStopReasonManual, CreatedAt: now.Add(-time.Hour), EndedAt: now.Add(-time.Minute),
	}
	sp.st.Workers[wStop.Name] = wStop
	sp.notifyConvErrorLocked(wStop, tStop.ID, "stopped card")
	eStop := sp.st.Entries[len(sp.st.Entries)-1]
	eStop.At = now.Add(-5 * time.Minute) // emitted BEFORE worker stop

	tUnknownStop.Status = "delivered"
	wUnknownStop := &Worker{
		Name: "larkx-leg-stop-unk", Kind: "codex", Thread: convUnknownStop.threadOf(""), Conv: convUnknownStop.ID, OwnerSession: true,
		Status: "gone", Ended: true, Stopped: true, CreatedAt: now.Add(-time.Hour), EndedAt: now.Add(-time.Minute),
	}
	sp.st.Workers[wUnknownStop.Name] = wUnknownStop
	sp.notifyConvErrorLocked(wUnknownStop, tUnknownStop.ID, "unknown stop reason card")
	eUnknownStop := sp.st.Entries[len(sp.st.Entries)-1]
	eUnknownStop.At = now.Add(-5 * time.Minute) // emitted BEFORE stop, but StopReason is empty/unknown

	tOldUnanswered.Status = "delivered"
	tNewerDeliv, thNewer := sp.prepareTriggerLocked(larkSource, convNewer.threadOf(""), "owner", "后续消息", "om_newer", "", "")
	tNewerDeliv.Status = "delivered"
	tNewerDeliv.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	sp.publishTriggerLocked(tNewerDeliv, thNewer)
	wOldFail := &Worker{
		Name: "larkx-old-fail", Kind: "codex", Thread: convNewer.threadOf(""), Conv: convNewer.ID, OwnerSession: true,
		Status: "error", Ended: true, RuntimeError: true, LastError: "真失败", LastFailedTrigger: tOldUnanswered.ID, CreatedAt: now.Add(-5 * time.Minute),
	}
	wNewHealthy := &Worker{
		Name: "larkx-new-healthy", Kind: "codex", Thread: convNewer.threadOf(""), Conv: convNewer.ID, OwnerSession: true,
		Status: "idle", CreatedAt: now,
	}
	sp.st.Workers[wOldFail.Name] = wOldFail
	sp.st.Workers[wNewHealthy.Name] = wNewHealthy
	sp.notifyConvErrorLocked(wOldFail, tOldUnanswered.ID, "t1 真失败，不能因 t2 送达或新会话就清")
	eOldUnanswered := sp.st.Entries[len(sp.st.Entries)-1]

	tUnc.Status = "delivered"
	tUnc.OwnerApproved = []ownerConfirm{{ID: "o_unc_1", Ext: larkxID, Action: "send_message", At: now.Add(-5 * time.Minute), Approved: true}}
	wUnc := &Worker{
		Name: "larkx-leg-unc", Kind: "codex", Thread: convUnc.threadOf(""), Conv: convUnc.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "timeout", LastFailedTrigger: tUnc.ID, CreatedAt: now,
	}
	sp.st.Workers[wUnc.Name] = wUnc
	sp.notifyConvErrorLocked(wUnc, tUnc.ID, "uncertain card")
	eUnc := sp.st.Entries[len(sp.st.Entries)-1]

	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	done := make(chan struct{})
	go func() {
		sp.reconcileStaleConvErrors()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("reconcileStaleConvErrors DEADLOCKED with db.SetMaxOpenConns(1)")
	}

	if got := loadEntryRetryTriggerFromDB(t, sp, "e900101"); got != "" {
		t.Fatalf("aged resolved DB-only card was not cleared: %q", got)
	}
	if got := loadEntryRetryTriggerFromDB(t, sp, "e900102"); got != tAgedKeep.ID {
		t.Fatalf("aged unresolved DB-only card was wrongly cleared: got %q want %q", got, tAgedKeep.ID)
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if wExec.RuntimeError || eExec.RetryTrigger != "" {
		t.Fatalf("legacy executed confirm not reconciled: worker=%+v entry=%q", wExec, eExec.RetryTrigger)
	}
	if eStop.RetryTrigger != "" {
		t.Fatalf("manually stopped pre-stop card not reconciled: %q", eStop.RetryTrigger)
	}
	if eUnknownStop.RetryTrigger != tUnknownStop.ID {
		t.Fatalf("stopped worker with unknown StopReason wrongly cleared card: got %q want %q", eUnknownStop.RetryTrigger, tUnknownStop.ID)
	}
	if !wOldFail.RuntimeError || wOldFail.LastFailedTrigger != tOldUnanswered.ID || eOldUnanswered.RetryTrigger != tOldUnanswered.ID {
		t.Fatalf("unresolved t1 was wrongly cleared just because t2 delivered / healthy worker launched: worker=%+v entry=%q", wOldFail, eOldUnanswered.RetryTrigger)
	}
	if !wUnc.RuntimeError || wUnc.LastFailedTrigger != tUnc.ID || eUnc.RetryTrigger != tUnc.ID {
		t.Fatalf("uncertain confirm was wrongly cleared on startup: worker=%+v entry=%q", wUnc, eUnc.RetryTrigger)
	}
}

// The queries run under the configured timeout, not under the default one. This
// looks at the deadline they get, so no time has to pass.
func TestReconcileStaleConvErrorsUsesItsTimeout(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_timeout_deadline", larkOwner)
	sp.st.Workers["larkx-deadline"] = &Worker{
		Name: "larkx-deadline", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "旧错误", LastFailedTrigger: trig.ID, CreatedAt: time.Now(),
	}
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	seen := &deadlineConnector{dsn: "file:" + filepath.Join(sp.dir, "herd.db") + "?_pragma=busy_timeout(5000)"}
	own := sp.db
	sp.db = sql.OpenDB(seen)
	defer func() { sp.db.Close(); sp.db = own }()

	const configured = 100 * reconcileStaleTimeout
	sp.reconcileTimeout = configured
	before := time.Now()
	sp.reconcileStaleConvErrors()
	after := time.Now()
	if len(seen.deadlines) == 0 {
		t.Fatal("no query was seen")
	}
	for _, d := range seen.deadlines {
		if d.Before(before.Add(configured)) || d.After(after.Add(configured)) {
			t.Fatalf("a query has %s left, want the configured %s", d.Sub(before), configured)
		}
	}
}

// deadlineConnector opens SQLite connections that note the deadline of each query.
type deadlineConnector struct {
	dsn       string
	deadlines []time.Time
}

func (c *deadlineConnector) Driver() driver.Driver { return &sqlite.Driver{} }

func (c *deadlineConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return deadlineConn{conn, c}, nil
}

type deadlineConn struct {
	driver.Conn
	seen *deadlineConnector
}

func (c deadlineConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	d, _ := ctx.Deadline()
	c.seen.deadlines = append(c.seen.deadlines, d)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c deadlineConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	d, _ := ctx.Deadline()
	c.seen.deadlines = append(c.seen.deadlines, d)
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func TestReconcileStaleConvErrorsSharedTimeoutAtomicNoSplitState(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	sp.db.SetMaxOpenConns(1)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_timeout_atomic", larkOwner)
	out := &OutboxItem{Ref: "atomic-ans-1", Conv: conv.ID, Kind: extproto.KindAnswer, Text: "已答", Trigger: trig.ID, State: extproto.DeliverySent, At: now, DoneAt: now}
	if err := h.saveThreadReply(out, conv.threadOf(""), true); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	trig.Status = "delivered"
	w := &Worker{
		Name: "larkx-timeout-atomic", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
		Status: "idle", RuntimeError: true, LastError: "旧错误", LastFailedTrigger: trig.ID, CreatedAt: now,
	}
	sp.st.Workers[w.Name] = w
	rawCard, _ := json.Marshal(Entry{
		ID: "e900201", Role: "collie", Thread: mainThread, Text: "aged card",
		Ref: w.Name, Tone: "error", RetryTrigger: trig.ID, RetryExt: larkxID, RetryConv: conv.ID, At: now.Add(-2 * time.Hour),
	})
	if _, err := sp.db.Exec(`INSERT INTO entries(id,n,at,thread,data,topic_key) VALUES(?,?,?,?,?,?)`,
		"e900201", idNum("e900201"), now.Add(-2*time.Hour).UnixNano(), mainThread, string(rawCard), ""); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Hold the single SQLite connection until the first reconcile has given up.
	holdTx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	sp.reconcileTimeout = 150 * time.Millisecond
	gaveUp := make(chan struct{})
	go func() {
		defer close(gaveUp)
		sp.reconcileStaleConvErrors()
	}()
	select {
	case <-gaveUp:
	case <-time.After(10 * time.Second):
		_ = holdTx.Rollback()
		t.Fatal("reconcileStaleConvErrors waits for a held DB connection past its timeout")
	}
	if err := holdTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	// Neither worker error nor DB card may be half-cleared after timeout!
	sp.mu.Lock()
	if !w.RuntimeError || w.LastFailedTrigger != trig.ID {
		sp.mu.Unlock()
		t.Fatalf("timed-out reconcile partially cleared worker in memory: %+v", w)
	}
	sp.mu.Unlock()
	if got := loadEntryRetryTriggerFromDB(t, sp, "e900201"); got != trig.ID {
		t.Fatalf("timed-out reconcile partially cleared DB card: got %q want %q", got, trig.ID)
	}

	// Once DB is free, reconcile clears BOTH worker and card atomically, within
	// the time the hub gives it.
	sp.reconcileTimeout = 0
	sp.reconcileStaleConvErrors()
	sp.mu.Lock()
	if w.RuntimeError || w.LastFailedTrigger != "" {
		sp.mu.Unlock()
		t.Fatalf("reconcile did not clear worker after DB unlocked: %+v", w)
	}
	sp.mu.Unlock()
	if got := loadEntryRetryTriggerFromDB(t, sp, "e900201"); got != "" {
		t.Fatalf("reconcile did not clear DB card after DB unlocked: %q", got)
	}
}

func TestOwnerConfirmDoActionFinalizesThreeStates(t *testing.T) {
	run := func(t *testing.T, extErr error, wantPending bool, wantState string) {
		sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == extproto.MActionsDo && extErr != nil {
				return nil, extErr
			}
			return extproto.ActionResult{Text: "ok"}, nil
		})
		now := time.Now()
		sp.nowFn = func() time.Time { return now }
		conv := InboxConv{ID: convID(larkxID, "group"), Ext: larkxID, Chat: "group", Name: "群", Kind: chatGroup, On: true, Anyone: true, LarkPublicEpoch: 1}
		putLarkActionConv(t, sp, h, conv)
		putLarkActionConv(t, sp, h, InboxConv{ID: convID(larkxID, "elsewhere"), Ext: larkxID, Chat: "elsewhere", Name: "目标群", Kind: chatGroup, On: true})

		c := ownerConfirm{
			ID: "o_doact_1", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "elsewhere", "text": "hello"},
			At:   now.Add(-time.Minute), Approved: true,
		}
		h.store.update(conv.ID, func(ic *InboxConv) {
			ic.setAsk("", func(a *ConvAsk) { a.Confirms = []ownerConfirm{c} })
		})
		sp.mu.Lock()
		trig, th := sp.prepareTriggerLocked(larkSource, conv.threadOf(""), "owner", "/ai 确认", "om_c1", "", "")
		trig.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
		trig.OwnerApproved = []ownerConfirm{c}
		sp.publishTriggerLocked(trig, th)
		w := Worker{
			Name: "w-act", PaneID: "w-act:p1", InstanceID: "inst-1",
			Thread: conv.threadOf(""), Conv: conv.ID, ConvTrigger: trig.ID, OwnerSession: true,
		}
		sp.st.Workers[w.Name] = &w
		sp.mu.Unlock()

		token := issueWorkerTokenForTest(t, sp, &w)
		rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
			"action": "send_message",
			"args":   map[string]any{confirmArg: c.ID},
		})
		if extErr != nil {
			var pe *extproto.Error
			if errors.As(extErr, &pe) && pe.Code == extproto.ErrInvalidParams && rec.Code != http.StatusBadRequest {
				t.Fatalf("expected HTTP 400 for invalid_params, got %d (%s)", rec.Code, rec.Body.String())
			}
		}

		fresh, _ := h.store.conv(conv.ID)
		ask := fresh.askOf("")
		hasPending := len(ask.Confirms) == 1 && ask.Confirms[0].ID == c.ID
		st, hasState := findConfirmState(ask.ConfirmStates, c.ID)
		if hasPending != wantPending {
			t.Fatalf("pending=%v want %v (confirms=%+v states=%+v)", hasPending, wantPending, ask.Confirms, ask.ConfirmStates)
		}
		if wantState == "" {
			if hasState {
				t.Fatalf("expected no ConfirmStates entry after restore, got %+v", st)
			}
		} else if !hasState || st.State != wantState {
			t.Fatalf("confirm state = (%v, %+v), want %q", hasState, st, wantState)
		}

		sp.mu.Lock()
		plan := sp.ownerConfirmRetryPlanLocked(fresh, "", trig)
		sp.mu.Unlock()
		if wantPending {
			if plan.allSucceeded() || len(plan.Pending) != 1 || plan.Pending[0].ID != c.ID {
				t.Fatalf("definite-not-sent confirm must stay retryable: plan=%+v", plan)
			}
		} else if wantState == ownerConfirmStateSucceeded {
			if !plan.allSucceeded() {
				t.Fatalf("succeeded confirm plan should be allSucceeded: plan=%+v", plan)
			}
		} else if wantState == ownerConfirmStateUncertain {
			if !plan.blockedByUncertain() || plan.allSucceeded() {
				t.Fatalf("uncertain confirm plan should block replay: plan=%+v", plan)
			}
		}
	}

	t.Run("success marks succeeded", func(t *testing.T) {
		run(t, nil, false, ownerConfirmStateSucceeded)
	})
	t.Run("invalid_params HTTP 400 restores pending and stays retryable", func(t *testing.T) {
		run(t, extproto.Errorf(extproto.ErrInvalidParams, "没发出去"), true, "")
	})
	t.Run("cannot_send restores pending", func(t *testing.T) {
		run(t, extproto.Errorf("cannot_send", "offline"), true, "")
	})
	t.Run("uncertain marks uncertain", func(t *testing.T) {
		run(t, extproto.Errorf("uncertain", "maybe sent"), false, ownerConfirmStateUncertain)
	})
	t.Run("transport error marks uncertain", func(t *testing.T) {
		run(t, errors.New("connection reset"), false, ownerConfirmStateUncertain)
	})
}

func TestConvStopWorkerIdleAndOutboxSuppressStopCard(t *testing.T) {
	t.Run("auto-sleep idle stop never emits stop-before-reply card", func(t *testing.T) {
		f := newFakeHerdr(t)
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"codex"}
		hrd.local.conn.dial = f.dial
		sp, h, _ := newConvRetryTestEnvWithHerdr(t, hrd)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, tOldFail := seedDedicatedLarkConv(t, sp, h, "oc_idle_sleep", larkOwner)
		h.store.update(conv.ID, func(c *InboxConv) { c.Name = "Idle Chat" })
		thread := conv.threadOf("")
		pane := f.add("ws-idle", "label", "larkx-idle-sleep", "codex", t.TempDir())

		sp.mu.Lock()
		tQueued, th := sp.prepareTriggerLocked(larkSource, thread, "owner", "刚排进来的请求", "om_idle_q", "", "")
		tQueued.Status = "queued"
		tQueued.WaitForConvWorker = true
		tQueued.Targets = []string{"larkx-idle-sleep"}
		tQueued.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
		sp.publishTriggerLocked(tQueued, th)

		w := &Worker{
			Name: "larkx-idle-sleep", Kind: "codex", Thread: thread, Conv: conv.ID, OwnerSession: true,
			Status: "idle", PaneID: pane, WorkspaceID: "ws-idle",
			RuntimeError: true, LastError: "旧失败", LastFailedTrigger: tOldFail.ID,
			CreatedAt: now.Add(-14 * time.Hour),
		}
		sp.st.Workers[w.Name] = w
		sp.notifyConvErrorLocked(w, tOldFail.ID, "旧失败未处理")
		oldCard := sp.st.Entries[len(sp.st.Entries)-1]
		oldCard.At = now.Add(-14 * time.Hour) // emitted well before idle auto-sleep EndedAt
		oldCardID := oldCard.ID
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		h.stopIdleConvWorker(w.Name, now.Add(-(convWorkerIdle + time.Hour)))

		sp.mu.Lock()
		if !w.Stopped || w.StopReason != workerStopReasonIdle {
			sp.mu.Unlock()
			t.Fatalf("expected idle worker to be stopped with reason=idle, got stopped=%v reason=%q", w.Stopped, w.StopReason)
		}
		for _, e := range sp.st.Entries {
			if e != nil && e.RetryTrigger == tQueued.ID {
				sp.mu.Unlock()
				t.Fatalf("auto-sleep idle stop wrongly emitted stop-before-reply card: %+v", e)
			}
		}
		if oldCard.RetryTrigger != tOldFail.ID {
			sp.mu.Unlock()
			t.Fatalf("auto-sleep idle stop wrongly cleared unresolved failure card: %q", oldCard.RetryTrigger)
		}
		sp.mu.Unlock()

		// Simulate restarting twice (loadState + reconcileStaleConvErrors):
		// the unresolved failure card emitted before idle auto-sleep must remain
		// intact in both memory and SQLite across restarts.
		for round := 1; round <= 2; round++ {
			reloaded, err := loadState(sp.db)
			if err != nil {
				t.Fatalf("round %d loadState: %v", round, err)
			}
			sp.mu.Lock()
			sp.st = reloaded
			sp.mu.Unlock()
			sp.reconcileStaleConvErrors()

			sp.mu.Lock()
			var foundCard *Entry
			for _, e := range sp.st.Entries {
				if e != nil && e.ID == oldCardID {
					foundCard = e
					break
				}
			}
			reloadedW := sp.st.Workers[w.Name]
			sp.mu.Unlock()
			if reloadedW == nil || !reloadedW.Stopped || reloadedW.StopReason != workerStopReasonIdle {
				t.Fatalf("round %d reloaded worker lost stop_reason=idle: %+v", round, reloadedW)
			}
			if foundCard == nil || foundCard.RetryTrigger != tOldFail.ID {
				t.Fatalf("round %d reload+reconcile wrongly cleared idle-stopped failure card in memory: %+v", round, foundCard)
			}
			if got := loadEntryRetryTriggerFromDB(t, sp, oldCardID); got != tOldFail.ID {
				t.Fatalf("round %d reload+reconcile wrongly cleared idle-stopped failure card in DB: got %q want %q", round, got, tOldFail.ID)
			}
		}
	})

	t.Run("manual stop skips stop card when final reply is already in outbox", func(t *testing.T) {
		for _, kind := range []string{extproto.KindAnswer, extproto.KindResult} {
			t.Run(kind, func(t *testing.T) {
				f := newFakeHerdr(t)
				hrd := newHerdr("", "test", t.TempDir())
				hrd.local.Online = true
				hrd.local.Agents = []string{"codex"}
				hrd.local.conn.dial = f.dial
				sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
				now := time.Now()
				sp.nowFn = func() time.Time { return now }

				conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_outbox_"+kind, larkOwner)
				h.store.update(conv.ID, func(c *InboxConv) { c.Name = "Outbox Chat" })
				thread := conv.threadOf("")
				pane := f.add("ws-ob-"+kind, "label", "larkx-ob-"+kind, "codex", t.TempDir())

				// Reply already entered ext_outbox (still pending), while wk.ConvTrigger was not cleared yet.
				if err := h.store.putOut(&OutboxItem{
					Ref: "ref-ob-" + kind, Conv: conv.ID, Kind: kind,
					Text: "答复已入发件箱", Trigger: trig.ID, State: outPending, At: now,
				}); err != nil {
					t.Fatal(err)
				}

				sp.mu.Lock()
				trig.Status = "delivered"
				w := &Worker{
					Name: "larkx-ob-" + kind, Kind: "codex", Thread: thread, Conv: conv.ID, OwnerSession: true,
					Status: "working", PaneID: pane, WorkspaceID: "ws-ob-" + kind,
					ConvTrigger: trig.ID, CreatedAt: now.Add(-time.Minute),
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

				sp.mu.Lock()
				defer sp.mu.Unlock()
				for _, e := range sp.st.Entries {
					if e != nil && e.RetryTrigger == trig.ID {
						t.Fatalf("manual stop wrongly emitted stop card when %s reply already in outbox: %+v", kind, e)
					}
				}
			})
		}
	})

	t.Run("manual stop still emits stop card when outbox only has progress placeholder", func(t *testing.T) {
		f := newFakeHerdr(t)
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"codex"}
		hrd.local.conn.dial = f.dial
		sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_progress_only", larkOwner)
		h.store.update(conv.ID, func(c *InboxConv) { c.Name = "Progress Chat" })
		thread := conv.threadOf("")
		pane := f.add("ws-prog", "label", "larkx-prog", "codex", t.TempDir())

		if err := h.store.putOut(&OutboxItem{
			Ref: "ref-prog-1", Conv: conv.ID, Kind: extproto.KindProgress,
			Text: "正在处理中...", Trigger: trig.ID, State: extproto.DeliverySent, At: now, DoneAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		sp.mu.Lock()
		trig.Status = "delivered"
		w := &Worker{
			Name: "larkx-prog", Kind: "codex", Thread: thread, Conv: conv.ID, OwnerSession: true,
			Status: "working", PaneID: pane, WorkspaceID: "ws-prog",
			ConvTrigger: trig.ID, CreatedAt: now.Add(-time.Minute),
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

		sp.mu.Lock()
		defer sp.mu.Unlock()
		found := false
		for _, e := range sp.st.Entries {
			if e != nil && e.RetryTrigger == trig.ID && strings.Contains(e.Text, "Progress Chat") {
				found = true
			}
		}
		if !found {
			t.Fatalf("manual stop failed to emit stop card when outbox only had progress placeholder")
		}
	})

	t.Run("manual stop of draft session never emits stop-before-reply card", func(t *testing.T) {
		f := newFakeHerdr(t)
		hrd := newHerdr("", "test", t.TempDir())
		hrd.local.Online = true
		hrd.local.Agents = []string{"codex"}
		hrd.local.conn.dial = f.dial
		sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		conv, _ := seedDedicatedLarkConv(t, sp, h, "oc_draft_stop", larkOwner)
		h.store.update(conv.ID, func(c *InboxConv) { c.Name = "Draft Chat" })
		pane1 := f.add("ws-draft-1", "label", "larkx-draft-req", "codex", t.TempDir())
		pane2 := f.add("ws-draft-2", "label", "larkx-draft-th", "codex", t.TempDir())

		sp.mu.Lock()
		// Case A: inbox-draft trigger queued/in-flight on an ext: conv worker.
		tDraftReq, th1 := sp.prepareTriggerLocked(inboxDraftSource, conv.threadOf(""), "user", "帮我起草回复", "", "", "")
		tDraftReq.Status = "delivered"
		tDraftReq.DraftRequest = &draftRequestAnchor{Source: larkSource}
		sp.publishTriggerLocked(tDraftReq, th1)
		tDraftQueued, _ := sp.prepareTriggerLocked(inboxDraftSource, conv.threadOf(""), "user", "排队草稿", "", "", "")
		tDraftQueued.Status = "queued"
		tDraftQueued.Targets = []string{"larkx-draft-req"}
		sp.publishTriggerLocked(tDraftQueued, th1)
		w1 := &Worker{
			Name: "larkx-draft-req", Kind: "codex", Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "working", PaneID: pane1, WorkspaceID: "ws-draft-1",
			ConvTrigger: tDraftReq.ID, DraftTrigger: tDraftReq.ID, CreatedAt: now.Add(-time.Minute),
		}
		sp.st.Workers[w1.Name] = w1

		// Case B: dedicated draft:* thread worker.
		draftThread := draftThreadPrefix + "d_123"
		tDraftThread, th2 := sp.prepareTriggerLocked(larkSource, draftThread, "owner", "草稿回合", "om_d1", "", "")
		tDraftThread.Status = "delivered"
		sp.publishTriggerLocked(tDraftThread, th2)
		w2 := &Worker{
			Name: "larkx-draft-th", Kind: "codex", Thread: draftThread, Conv: conv.ID, OwnerSession: true,
			Status: "working", PaneID: pane2, WorkspaceID: "ws-draft-2",
			ConvTrigger: tDraftThread.ID, CreatedAt: now.Add(-time.Minute),
		}
		sp.st.Workers[w2.Name] = w2
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		if err := srv.stopWorkerGeneration(context.Background(), w1.Name, true, w1.CreatedAt); err != nil {
			t.Fatalf("stop w1: %v", err)
		}
		if err := srv.stopWorkerGeneration(context.Background(), w2.Name, true, w2.CreatedAt); err != nil {
			t.Fatalf("stop w2: %v", err)
		}

		sp.mu.Lock()
		defer sp.mu.Unlock()
		for _, e := range sp.st.Entries {
			if e != nil && (e.RetryTrigger == tDraftReq.ID || e.RetryTrigger == tDraftQueued.ID || e.RetryTrigger == tDraftThread.ID) {
				t.Fatalf("manual stop of draft session wrongly emitted stop-before-reply card: %+v", e)
			}
		}
	})
}

func TestConvRetryEntriesUsePartialIndexAndBatchClear(t *testing.T) {
	sp, _, _ := newConvRetryTestEnv(t)
	checkPlan := func(name, query string, args ...any) {
		t.Helper()
		rows, err := sp.db.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatalf("%s explain: %v", name, err)
		}
		defer rows.Close()
		var plan strings.Builder
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatalf("%s scan: %v", name, err)
			}
			plan.WriteString(detail)
			plan.WriteByte('\n')
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s rows err: %v", name, err)
		}
		got := plan.String()
		if !strings.Contains(got, "entries_retry_trigger") {
			t.Fatalf("%s did not use entries_retry_trigger index:\n%s", name, got)
		}
	}

	checkPlan("batch lookup",
		`SELECT id FROM entries WHERE json_extract(data, '$.retry_trigger') IS NOT NULL AND json_extract(data, '$.retry_trigger') != '' AND json_extract(data, '$.retry_trigger') IN (?, ?)`,
		"t1", "t2",
	)
	checkPlan("reconcile scan",
		`SELECT id, data FROM entries WHERE json_extract(data, '$.retry_trigger') IS NOT NULL AND json_extract(data, '$.retry_trigger') != ''`,
	)

	now := time.Now()
	insert := func(id, retryTrig string) {
		raw, _ := json.Marshal(Entry{
			ID: id, Role: "collie", Thread: mainThread, Text: "card " + id,
			Tone: "error", RetryTrigger: retryTrig, RetryExt: larkxID, RetryConv: "larkx:oc_idx", At: now,
		})
		if _, err := sp.db.Exec(`INSERT INTO entries(id,n,at,thread,data,topic_key) VALUES(?,?,?,?,?,?)`,
			id, idNum(id), now.UnixNano(), mainThread, string(raw), ""); err != nil {
			t.Fatal(err)
		}
	}
	insert("e910001", "t9101")
	insert("e910002", "t9102")
	insert("e910003", "t9103")

	sp.mu.Lock()
	changed := sp.clearConvRetryEntriesLocked([]string{"t9101", "t9102"})
	sp.mu.Unlock()
	if !changed {
		t.Fatalf("expected batch clear to report changed=true")
	}
	if got := loadEntryRetryTriggerFromDB(t, sp, "e910001"); got != "" {
		t.Fatalf("e910001 not cleared: %q", got)
	}
	if got := loadEntryRetryTriggerFromDB(t, sp, "e910002"); got != "" {
		t.Fatalf("e910002 not cleared: %q", got)
	}
	if got := loadEntryRetryTriggerFromDB(t, sp, "e910003"); got != "t9103" {
		t.Fatalf("unrelated e910003 wrongly cleared: %q", got)
	}
}
