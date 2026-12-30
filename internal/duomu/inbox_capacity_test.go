package duomu

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkxCapacityWait(t *testing.T) {
	t.Run("live", func(t *testing.T) { testLarkxCapacityWait(t, false) })
	t.Run("restart", func(t *testing.T) { testLarkxCapacityWait(t, true) })
}

func testLarkxCapacityWait(t *testing.T, restart bool) {
	f := newBotTestFixture(t)
	stubHubAgent(t, "claude")
	f.sp.s.herdr.local.Home = f.sp.s.home
	f.terminal.add("router", routerLabel, routerName, "claude", f.sp.routerDir())
	f.terminal.onCreate = func(p *fakePane) { p.sim = true }
	f.h.mu.Lock()
	f.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	f.h.cat[larkxID].Defaults.Handler = handlerAgent
	f.h.mu.Unlock()
	f.sp.st.Settings.WorkerKind = "claude"
	f.sp.st.Settings.MaxWorkersPerNode = 1
	f.sp.st.Workers["busy"] = &Worker{Name: "busy", Kind: "claude", Status: "working", CreatedAt: time.Now()}
	mine := true
	msg := extproto.Message{ChatID: "oc_dm", ChatKind: "dm", ID: "m-full", Sender: "you", Owner: &mine, Text: "/ai capacity-sentinel"}
	botReceive(t, f.account, msg)
	if len(f.sp.st.Triggers) != 1 {
		t.Fatalf("triggers=%d", len(f.sp.st.Triggers))
	}
	req := f.sp.st.Triggers[0]
	c, ok := f.h.store.conv(convID(larkxID, msg.ChatID))
	if !ok || !req.WaitForConvWorker || req.Status != "queued" {
		t.Fatal("request did not enter dedicated queue")
	}
	f.h.startConvWorker(c, "", Worker{}, req, larkBotRoute{})
	f.sp.sendConvProgress()
	restored, err := loadState(f.sp.db)
	if err != nil {
		t.Fatal(err)
	}
	saved := restored.trigger(req.ID)
	if saved == nil || !saved.WaitForConvWorker || req.ConvCapacitySince.IsZero() || !req.ConvCapacitySince.Equal(saved.ConvCapacitySince) {
		t.Fatal("dedicated trigger missing after restart")
	}
	n := len(f.h.store.outs("conv = ?", c.ID))
	t.Logf("1/1 busy: status=%s persisted=%s outbox=%d deliveries=%d", req.Status, saved.Status, n, len(req.Deliveries))
	if req.Status != "queued" || saved.Status != "queued" || n != 0 || len(req.Deliveries) > 0 {
		t.Fatal("capacity exhaustion must leave the request queued")
	}
	if req.convCapacityRetryAt.IsZero() || !saved.convCapacityRetryAt.IsZero() {
		t.Fatal("retry delay should apply only until restart")
	}

	// A follow-up in the same conversation must survive alongside the first request.
	requests := []*Trigger{req}
	if !restart {
		follow := msg
		follow.ID, follow.Text = "m-more", "/ai more-info"
		botReceive(t, f.account, follow)
		if len(f.sp.st.Triggers) != 2 {
			t.Fatal("follow-up did not join the queue")
		}
		next := f.sp.st.Triggers[1]
		f.h.startConvWorker(c, "", Worker{}, next, larkBotRoute{})
		if next.Status != "queued" {
			t.Fatalf("follow-up status=%s", next.Status)
		}
		requests = append(requests, next)
	}

	// Free the slot, then exercise the ordinary scheduler with no manual retry.
	if restart {
		// Advance to the first notice before restarting. A second tick after
		// restart must reuse the saved notice and dispatch the original trigger.
		now := req.ConvCapacitySince.Add(convCapacityNoticeDelay)
		f.sp.nowFn = func() time.Time { return now }
		f.sp.mu.Lock()
		routed := f.sp.routeExtensionLocked(req, nil, nil, false)
		f.sp.mu.Unlock()
		if routed {
			t.Fatal("request routed on full machine")
		}
		waitFor(t, "durable queue notice", func() bool {
			f.sp.mu.Lock()
			defer f.sp.mu.Unlock()
			return req.ConvCapacityNotified && len(f.sends) > 0
		})
		sent := <-f.sends
		if sent.Kind != extproto.KindProgress || sent.Chat != msg.ChatID || sent.ReplyTo != msg.ID || !strings.Contains(sent.Text, convCapacityWaitingText) {
			t.Fatal("missing or misrouted queue notice")
		}
		waitFor(t, "queue notice receipt", func() bool {
			item := f.h.store.out(sent.Ref)
			return item != nil && item.State == extproto.DeliverySent
		})
		f.sp.mu.Lock()
		reloadWorkerTestState(t, f.sp)
		f.sp.mu.Unlock()
		req = f.sp.st.trigger(req.ID)
		if req == nil || !req.ConvCapacityNotified {
			t.Fatal("notice lost on reload")
		}
		requests[0] = req
	} else {
		now := requests[len(requests)-1].convCapacityRetryAt.Add(time.Second)
		f.sp.nowFn = func() time.Time { return now }
	}
	delete(f.sp.st.Workers, "busy")
	// A duplicate adapter handover must not create another request.
	botReceive(t, f.account, msg)
	if len(f.sp.st.Triggers) != len(requests) {
		t.Fatalf("duplicate handover created %d triggers", len(f.sp.st.Triggers))
	}
	tickFully(t, f.sp)
	waitFor(t, "dedicated worker launch", func() bool {
		_, busy := f.h.starting.Load(c.ID)
		return !busy
	})
	tickFully(t, f.sp)
	tickFully(t, f.sp)
	if starts := f.terminal.count("agent.start"); starts != 1 {
		t.Fatalf("worker starts=%d, status=%s, events=%s", starts, req.Status, chatEvents(f.sp))
	}
	for i, request := range requests {
		if i > 0 {
			// Feishu serializes answers on a dedicated worker. Finish the prior
			// turn before the scheduler can deliver the follow-up.
			if request.Status != "queued" {
				t.Fatalf("follow-up overtook an active turn: %s", request.Status)
			}
			prev := requests[i-1]
			current, ok := f.h.store.conv(c.ID)
			w := f.sp.st.Workers[current.OwnerWorker]
			if !ok || w == nil || w.ConvTrigger != prev.ID {
				t.Fatal("first turn lost its dedicated worker")
			}
			f.sp.clearConvTriggerWithCleanup(w, prev.ID, false)
			f.terminal.mu.Lock()
			f.terminal.panes[w.PaneID].status = "idle"
			f.terminal.mu.Unlock()
			tickFully(t, f.sp)
			tickFully(t, f.sp)
		}
		assertCapacityDelivery(t, f, c, request)
	}
}

func assertCapacityDelivery(t *testing.T, f *botTestFixture, c InboxConv, req *Trigger) {
	t.Helper()
	f.terminal.mu.Lock()
	var delivered int
	for _, p := range f.terminal.panes {
		for _, prompt := range p.said {
			events := strings.Count(prompt, "#"+req.ID+" · ")
			if events > 0 && p.name == routerName {
				t.Error("dedicated request leaked to router")
			}
			delivered += events
		}
	}
	f.terminal.mu.Unlock()
	if delivered != 1 || req.Status != "delivered" {
		t.Fatalf("worker received request %s %d times, status=%s", req.ID, delivered, req.Status)
	}
	send := func() (*OutboxItem, error) {
		out, _, err := f.h.sendOutMessageWithWake(req.Thread, "ok", extproto.KindAnswer, runInfo{}, req.ID, nil, nil, nil, "", 3*time.Second)
		return out, err
	}
	answer, err := send()
	if err != nil || answer == nil || answer.State != extproto.DeliverySent {
		t.Fatalf("answer=%+v error=%v", answer, err)
	}
	if _, err := send(); !errors.Is(err, errDuplicateTriggerReply) {
		t.Fatalf("duplicate reply: got %v", err)
	}
	select {
	case sent := <-f.sends:
		if sent.Kind != extproto.KindAnswer || sent.Chat != c.Chat || sent.ReplyTo != req.Ref || sent.Ref != answer.Ref {
			t.Fatalf("answer for %s went to wrong request or chat", req.ID)
		}
	default:
		t.Fatal("missing answer on adapter")
	}
	if len(f.sends) != 0 {
		t.Fatal("extra send to adapter")
	}
}

func TestLarkxCapacityReconnect(t *testing.T) {
	f := newBotTestFixture(t)
	node := docTurnNode(t, f.sp, f.h)
	const machine = "fixture-node"
	f.h.mu.Lock()
	f.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: machine}
	f.h.cat[larkxID].Defaults.Handler = handlerAgent
	f.h.mu.Unlock()
	f.sp.st.Settings.WorkerKind = "claude"
	f.sp.st.Settings.MaxWorkersPerNode = 1
	f.sp.st.Workers["busy"] = &Worker{Name: "busy", Machine: machine, Status: "working"}
	mine := true
	botReceive(t, f.account, extproto.Message{ChatID: "remote", ChatKind: "dm", ID: "m-remote", Sender: "you", Owner: &mine, Text: "/ai hello"})
	c, ok := f.h.store.conv(convID(larkxID, "remote"))
	if !ok || len(f.sp.st.Triggers) != 1 {
		t.Fatal("missing remote request")
	}
	req := f.sp.st.Triggers[0]
	f.h.startConvWorker(c, "", Worker{}, req, larkBotRoute{})
	since := req.ConvCapacitySince
	if since.IsZero() {
		t.Fatal("request did not wait for a remote slot")
	}
	now := req.convCapacityRetryAt.Add(time.Second)
	f.sp.nowFn = func() time.Time { return now }
	herdr := f.sp.s.herdr
	m, err := herdr.machine(machine)
	if err != nil {
		t.Fatal(err)
	}
	herdr.detach(machine, m)
	delete(f.sp.st.Workers, "busy")
	if routeDocTurn(f.sp, node, req) {
		t.Fatal("delivery routed while offline")
	}
	waitFor(t, "offline launch to defer", func() bool {
		_, busy := f.h.starting.Load(c.ID)
		return !busy
	})
	if req.Status != "queued" || !req.ConvCapacitySince.Equal(since) || len(req.Deliveries) > 0 {
		t.Fatal("disconnect lost or reset the capacity wait")
	}
	m.Online = true
	herdr.attach(m)
	now = now.Add(time.Second)
	w := docTurnWorker(t, f.sp, f.h, node, c, req)
	if w == nil || w.Machine != machine {
		t.Fatal("did not resume on original machine")
	}
	deliverDocTurn(t, f.sp, w, req)
}
