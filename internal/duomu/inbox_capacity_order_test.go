package duomu

import (
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestConvCapacityOlderWaiterGetsFreeSlot(t *testing.T) {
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
	receive := func(id string) (InboxConv, *Trigger) {
		t.Helper()
		botReceive(t, f.account, extproto.Message{ID: id, ChatID: id, ChatKind: "dm", Sender: "you", Owner: &mine, Text: "/ai test"})
		c, ok := f.h.store.conv(convID(larkxID, id))
		if !ok {
			t.Fatal("missing conversation")
		}
		return c, f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	}
	old, first := receive("old")
	f.h.startConvWorker(old, "", Worker{}, first, larkBotRoute{})
	if first.convCapacityRetryAt.IsZero() {
		t.Fatal("first request did not back off")
	}
	delete(f.sp.st.Workers, "busy")
	next, second := receive("new")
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
		f.h.retryCapacityNotice(items[0], extproto.Errorf(extproto.ErrNotReady, "not ready"))
	}
	if n := len(f.h.store.pendingOutsFor(larkxID)); n != 0 || req.Status != "queued" {
		t.Fatal("retry budget did not settle just the notice")
	}
}
