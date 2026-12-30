package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func newCapacityQueue(t *testing.T) (*botTestFixture, func(string, string) (InboxConv, *Trigger)) {
	t.Helper()
	f := newBotTestFixture(t)
	stubHubAgent(t, "claude")
	f.sp.s.herdr.local.Home = f.sp.s.home
	f.terminal.onCreate = func(p *fakePane) { p.sim = true }
	f.h.mu.Lock()
	f.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	f.h.cat[larkxID].Defaults.Handler = handlerAgent
	f.h.mu.Unlock()
	f.sp.st.Settings.MaxWorkersPerNode = 1
	f.sp.st.Settings.WorkerKind = "claude"
	f.sp.st.Workers["busy"] = &Worker{Name: "busy", Status: "working"}
	mine := true
	receive := func(chat, id string) (InboxConv, *Trigger) {
		t.Helper()
		botReceive(t, f.account, extproto.Message{ID: id, ChatID: chat, ChatKind: "dm", Sender: "you", Owner: &mine, Text: "/ai test"})
		c, ok := f.h.store.conv(convID(larkxID, chat))
		if !ok {
			t.Fatal("missing conversation")
		}
		return c, f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	}
	return f, receive
}

func TestConvCapacityOlderWaiterGetsFreeSlot(t *testing.T) {
	f, receive := newCapacityQueue(t)
	old, first := receive("old", "old")
	f.h.startConvWorker(old, "", Worker{}, first, larkBotRoute{})
	if first.convCapacityRetryAt.IsZero() {
		t.Fatal("first request did not back off")
	}
	delete(f.sp.st.Workers, "busy")
	next, second := receive("new", "new")
	if f.sp.yieldToCapacityWaiter(second, "different-node") {
		t.Fatal("unrelated node blocked")
	}
	f.h.startConvWorker(next, "", Worker{}, second, larkBotRoute{})
	if second.ConvCapacitySince.IsZero() || f.terminal.count("agent.start") != 0 || !first.convCapacityRetryAt.IsZero() {
		t.Fatal("new request took the available slot")
	}
	restored, err := loadState(f.sp.db)
	if err != nil {
		t.Fatal(err)
	}
	f.sp.st = restored
	delete(f.sp.st.Workers, "busy")
	first, second = restored.trigger(first.ID), restored.trigger(second.ID)
	f.h.startConvWorker(next, "", Worker{}, second, larkBotRoute{})
	f.h.startConvWorker(old, "", Worker{}, first, larkBotRoute{})
	old, _ = f.h.store.conv(old.ID)
	if f.terminal.count("agent.start") != 1 || old.OwnerWorker == "" || second.Status != "queued" {
		t.Fatal("restart broke FIFO")
	}
}

func TestConvCapacityNoticeBudget(t *testing.T) {
	f, req, _, msg := capacityNoticeFixture(t)
	now := req.ConvCapacitySince.Add(convCapacityNoticeDelay)
	f.sp.nowFn = func() time.Time { return now }
	c, _ := f.h.store.conv(convID(larkxID, msg.ChatID))
	key := c.convKey(msg.Thread)
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	for range convNoticeMaxFailures {
		f.sp.noteCapacityNoticeFailureLocked(req, false)
	}
	if f.sp.startCapacityNoticeLocked(req, key, false) || req.Status != "queued" {
		t.Fatal("failed notice blocked dispatch")
	}
	for range convNoticeMaxFailures {
		f.sp.noteCapacityNoticeFailureLocked(req, true)
	}
	now = now.Add(convCapacityTimeout)
	if !f.sp.startCapacityNoticeLocked(req, key, true) || req.CancelReason != "capacity-timeout" {
		t.Fatal("failed notice blocked timeout")
	}
}

func TestCapacityNoticeOutboxAttemptLimit(t *testing.T) {
	f, req, _, _ := capacityNoticeFixture(t)
	if err := f.h.sendCapacityNotice(req.Thread, req.ID, convCapacityWaitingText, false); err != nil {
		t.Fatal(err)
	}
	items := f.h.store.pendingOutsFor(larkxID)
	if len(items) != 1 {
		t.Fatal("missing notice")
	}
	for range convNoticeMaxFailures {
		f.h.retryCapacityNotice(items[0], extproto.Errorf(extproto.ErrTimeout, "send timed out"))
	}
	if n := len(f.h.store.pendingOutsFor(larkxID)); n != 0 || req.Status != "queued" {
		t.Fatal("retry budget did not settle just the notice")
	}
}

func settleCapacityQueue(t *testing.T, f *botTestFixture, ids ...string) {
	t.Helper()
	for range 5 {
		tickFully(t, f.sp)
		for _, id := range ids {
			waitFor(t, "worker launch", func() bool { _, busy := f.h.starting.Load(id); return !busy })
		}
	}
}

func TestConvCapacityReplayDoesNotBlockQueue(t *testing.T) {
	f, receive := newCapacityQueue(t)
	now := time.Now()
	f.sp.nowFn = func() time.Time { return now }
	x, a := receive("x", "a")
	f.h.startConvWorker(x, "", Worker{}, a, larkBotRoute{})
	now = now.Add(time.Second)
	_, b := receive("x", "b")
	f.h.startConvWorker(x, "", Worker{}, b, larkBotRoute{})
	delete(f.sp.st.Workers, "busy")
	now = now.Add(convCapacityRetry)
	settleCapacityQueue(t, f, x.ID, convID(larkxID, "y"))
	if a.Status != "delivered" || b.Status != "queued" || b.ConvCapacitySince.IsZero() {
		t.Fatalf("A=%s B=%s", a.Status, b.Status)
	}
	now = now.Add(time.Second)
	y, c := receive("y", "c")
	f.h.startConvWorker(y, "", Worker{}, c, larkBotRoute{})
	if !b.ConvCapacitySince.Before(c.ConvCapacitySince) {
		t.Fatal("C must queue after B")
	}
	now = now.Add(time.Second)
	x, _ = f.h.store.conv(x.ID)
	f.sp.mu.Lock()
	w := f.sp.st.Workers[x.OwnerWorker]
	w.ConvTrigger = ""
	w.markEnded(now)
	w.PaneID, w.WorkspaceID = "", ""
	ok := f.sp.requeueConvTriggerLocked(a, convChannelTarget{Kind: "claude"}, true, false)
	f.sp.mu.Unlock()
	if !ok {
		t.Fatal("requeue A")
	}
	starts := f.terminal.count("agent.start")
	for range 3 {
		now = now.Add(convCapacityRetry)
		settleCapacityQueue(t, f, x.ID, convID(larkxID, "y"))
	}
	if n := f.terminal.count("agent.start") - starts; n != 1 || a.Status != "delivered" || b.Status != "queued" || c.Status != "queued" {
		t.Fatalf("new starts=%d A=%s B=%s C=%s", n, a.Status, b.Status, c.Status)
	}
}

func TestConvCapacityRandomReplayProgress(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 7))
	for trial := range 12 {
		var threads [8]int
		for i := range threads {
			threads[i] = rng.IntN(4)
		}
		replay, dispatch := rng.Perm(len(threads))[:3], rng.Perm(len(threads))
		t.Run(fmt.Sprint(trial), func(t *testing.T) {
			f, receive := newCapacityQueue(t)
			now := time.Now()
			f.sp.nowFn = func() time.Time { return now }
			var requests []*Trigger
			var chats []InboxConv
			for i, thread := range threads {
				chat, req := receive(fmt.Sprintf("chat%d", thread), fmt.Sprintf("m%d", i))
				chats = append(chats, chat)
				requests = append(requests, req)
				now = now.Add(time.Millisecond)
				f.h.startConvWorker(chat, "", Worker{}, req, larkBotRoute{})
				if req.ConvCapacitySince.IsZero() {
					t.Fatal("request did not queue")
				}
			}
			for _, i := range replay {
				now = now.Add(time.Millisecond)
				f.sp.mu.Lock()
				ok := f.sp.requeueConvTriggerLocked(requests[i], convChannelTarget{Kind: "claude"}, true, false)
				f.sp.mu.Unlock()
				if !ok {
					t.Fatal("requeue")
				}
				f.h.startConvWorker(chats[i], "", Worker{}, requests[i], larkBotRoute{})
			}
			delete(f.sp.st.Workers, "busy")
			now = now.Add(convCapacityRetry)
			for _, i := range dispatch {
				f.h.startConvWorker(chats[i], "", Worker{}, requests[i], larkBotRoute{})
				if f.terminal.count("agent.start") == 1 {
					return
				}
			}
			t.Fatal("free slot but no worker started")
		})
	}
}

func TestCapacityNoticeNotReadyPreservesAttempts(t *testing.T) {
	f, req, run, _ := capacityNoticeFixture(t)
	if err := f.h.sendCapacityNotice(req.Thread, req.ID, convCapacityExpiredText, true); err != nil {
		t.Fatal(err)
	}
	req.Status, req.CancelReason = "ignored", "capacity-timeout"
	pending := f.h.store.pendingOutsFor(larkxID)
	if len(pending) != 1 {
		t.Fatal("missing timeout notice")
	}
	var calls atomic.Int32
	warming := attachFakeLarkxMediaPeer(t, f.h, "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MChannelSend {
			t.Errorf("unexpected method %s", method)
		}
		calls.Add(1)
		return nil, extproto.Errorf(extproto.ErrNotReady, "starting")
	})
	warming.man = run.man
	for range convNoticeMaxFailures {
		f.h.retryPendingSends(warming)
	}
	if calls.Load() != convNoticeMaxFailures {
		t.Fatalf("not-ready responses=%d", calls.Load())
	}
	if got := f.h.store.out(pending[0].Ref); got.State != outPending || got.Tries != 0 {
		t.Fatalf("state=%s tries=%d", got.State, got.Tries)
	}
	f.h.retryPendingSends(run)
	if got := f.h.store.out(pending[0].Ref); got.State != extproto.DeliverySent || got.Tries != 1 || len(f.sends) != 1 {
		t.Fatalf("state=%s tries=%d sends=%d", got.State, got.Tries, len(f.sends))
	}
}

// A retry backs off on another node, so the follow-up can launch locally.
func TestConvCapacityRetryBehindFollowUp(t *testing.T) {
	t.Run("retry", func(t *testing.T) { testCapacityFollowUp(t, false) })
	t.Run("already answered", func(t *testing.T) { testCapacityFollowUp(t, true) })
}

func testCapacityFollowUp(t *testing.T, answered bool) {
	f, receive := newCapacityQueue(t)
	delete(f.sp.st.Workers, "busy")
	c, a := receive("x", "retry")
	f.sp.mu.Lock()
	ok := f.sp.requeueConvTriggerLocked(a, convChannelTarget{Kind: "claude"}, true, false) && f.sp.recordCapacityWaitLocked(a, "other")
	f.sp.mu.Unlock()
	if !ok {
		t.Fatal("queue retry")
	}
	_, b := receive("x", "follow")
	settleCapacityQueue(t, f, c.ID)
	if a.Status != "queued" || b.Status != "delivered" {
		t.Fatalf("during follow-up: retry=%s follow=%s", a.Status, b.Status)
	}
	c, _ = f.h.store.conv(c.ID)
	w := f.sp.st.Workers[c.OwnerWorker]
	if w == nil || w.ConvTrigger != b.ID {
		t.Fatal("follow-up is not running")
	}
	if answered {
		if err := f.h.store.putOut(&OutboxItem{Ref: "late", Conv: c.ID, Kind: extproto.KindAnswer, Trigger: a.ID, State: extproto.DeliverySent, At: time.Now(), Text: "late answer"}); err != nil {
			t.Fatal(err)
		}
		settleCapacityQueue(t, f, c.ID)
		if a.Status != "delivered" || w.BotAgentRetiring || f.terminal.count("agent.prompt") != 1 {
			t.Fatal("answered retry disturbed the follow-up or ran twice")
		}
		return
	}
	f.terminal.mu.Lock()
	f.terminal.panes[w.PaneID].status = "idle"
	f.terminal.mu.Unlock()
	f.sp.mu.Lock()
	w.ConvTrigger, w.Status = "", "idle"
	now := a.ConvCapacitySince.Add(convCapacityRetry)
	f.sp.nowFn = func() time.Time { return now }
	f.sp.mu.Unlock()
	settleCapacityQueue(t, f, c.ID)
	if a.Status != "delivered" || a.ConvRetryWorker == nil || f.terminal.count("agent.prompt") != 2 {
		t.Fatalf("after follow-up: retry=%s bound=%v prompts=%d", a.Status, a.ConvRetryWorker, f.terminal.count("agent.prompt"))
	}
}

func TestConvCapacityRetryFailureWithoutNotice(t *testing.T) {
	f, req, run, msg := capacityNoticeFixture(t)
	c, _ := f.h.store.conv(convID(larkxID, msg.ChatID))
	req.ConvRetried = true
	f.h.failConvStart(c, req, "unavailable")
	tickFully(t, f.sp)
	waitFor(t, "failure notice", func() bool { return len(f.h.store.pendingOutsFor(larkxID)) > 0 })
	f.h.retryPendingSends(run)
	tickFully(t, f.sp)
	f.h.retryPendingSends(run)
	if len(f.sends) != 1 || (<-f.sends).Text != "这次模型没有回答，可以换个说法再试。" {
		t.Fatal("missing or duplicate failure notice")
	}
}
