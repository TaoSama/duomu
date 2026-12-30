package duomu

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestConvCapacityCancellation(t *testing.T) {
	for _, reason := range []string{"recalled", "capacity-timeout"} {
		t.Run(reason, func(t *testing.T) {
			f := newBotTestFixture(t)
			f.h.mu.Lock()
			f.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
			f.h.cat[larkxID].Defaults.Handler = handlerAgent
			f.h.mu.Unlock()
			f.sp.st.Settings.MaxWorkersPerNode = 1
			f.sp.st.Workers["busy"] = &Worker{Name: "busy", Status: "working"}
			mine := true
			msg := extproto.Message{ChatID: "oc_dm", ChatKind: "dm", ID: "cancel-me", Sender: "you", Owner: &mine, Text: "/ai test"}
			botReceive(t, f.account, msg)
			req := f.sp.st.Triggers[0]
			c, ok := f.h.store.conv(convID(larkxID, msg.ChatID))
			if !ok {
				t.Fatal("conversation not registered")
			}
			f.h.startConvWorker(c, "", Worker{}, req, larkBotRoute{})
			if req.ConvCapacitySince.IsZero() {
				t.Fatal("missing capacity timestamp")
			}
			now := req.ConvCapacitySince.Add(convCapacityTimeout)
			if reason == "recalled" {
				now = req.ConvCapacitySince.Add(convCapacityRetry)
				msg.View = &extproto.MessageView{Kind: "recalled"}
				botReceive(t, f.account, msg)
			}
			restored, err := loadState(f.sp.db)
			if err != nil {
				t.Fatal(err)
			}
			f.sp.st = restored
			req = restored.trigger(req.ID)
			f.sp.nowFn = func() time.Time { return now }
			delete(restored.Workers, "busy")
			tickFully(t, f.sp)
			waitFor(t, "capacity wait cancellation", func() bool {
				_, busy := f.h.starting.Load(c.ID)
				return !busy
			})
			tickFully(t, f.sp)
			saved, err := loadState(f.sp.db)
			if err != nil {
				t.Fatal(err)
			}
			tr := saved.trigger(req.ID)
			if tr.Status != "ignored" || tr.CancelReason != reason || f.terminal.count("agent.start") != 0 {
				t.Fatalf("status=%s reason=%s launches=%d", tr.Status, tr.CancelReason, f.terminal.count("agent.start"))
			}
			want := 0
			if reason == "capacity-timeout" {
				want = 1
			}
			if n := len(f.h.store.outs("conv = ?", c.ID)); n != want {
				t.Fatalf("notices=%d want %d", n, want)
			}
		})
	}
}

func TestConvCapacityOtherLaunchErrors(t *testing.T) {
	sp := new(Super)
	for _, category := range []string{"capacity", "login", "configuration", "unavailable", "retry"} {
		if handled, wake := sp.waitForConvCapacity(&Trigger{}, launchError(category, errors.New("not a worker limit"))); handled || wake {
			t.Fatalf("intercepted %s", category)
		}
	}
}

func TestConvCapacityFailureAfterNotice(t *testing.T) {
	for _, runtimeFailure := range []bool{false, true} {
		t.Run(map[bool]string{false: "launch", true: "runtime"}[runtimeFailure], func(t *testing.T) {
			f, req, run, msg := capacityNoticeFixture(t)
			now := req.ConvCapacitySince.Add(convCapacityNoticeDelay - time.Nanosecond)
			f.sp.nowFn = func() time.Time { return now }
			c, ok := f.h.store.conv(convID(larkxID, msg.ChatID))
			if !ok {
				t.Fatal("missing conversation")
			}
			key := c.convKey(msg.Thread)
			f.sp.mu.Lock()
			early := f.sp.startCapacityNoticeLocked(req, key, false)
			now = now.Add(time.Nanosecond)
			due := f.sp.startCapacityNoticeLocked(req, key, false)
			f.sp.mu.Unlock()
			if early || !due {
				t.Fatalf("notice timing: early=%v due=%v", early, due)
			}
			waitFor(t, "notice stored", func() bool {
				f.sp.mu.Lock()
				defer f.sp.mu.Unlock()
				return req.ConvCapacityNotified
			})
			f.h.retryPendingSends(run)
			if len(f.sends) != 1 || !strings.HasPrefix((<-f.sends).Text, convCapacityWaitingText) {
				t.Fatal("expected one waiting notice")
			}
			if runtimeFailure {
				f.sp.mu.Lock()
				req.Status = "delivered"
				f.sp.notifyConvErrorLocked(&Worker{Name: "failed-agent", Conv: key}, req.ID, "run failed")
				f.sp.mu.Unlock()
			} else {
				f.h.failConvStart(c, req, "invalid configuration")
				tickFully(t, f.sp)
			}
			waitFor(t, "terminal notice persisted", func() bool {
				f.sp.mu.Lock()
				defer f.sp.mu.Unlock()
				return !req.ConvCapacityNotified
			})
			f.h.retryPendingSends(run)
			f.h.retryPendingSends(run)
			if len(f.sends) != 1 || !strings.HasPrefix((<-f.sends).Text, convCapacityFailedText) {
				t.Fatal("missing or duplicate failure notice")
			}
		})
	}
}

func TestConvCapacityGroupMember(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	f.h.mu.Lock()
	set := f.h.sets[larkxID]
	set.Machine = ""
	f.h.sets[larkxID] = set
	f.h.mu.Unlock()
	f.sp.st.Settings.MaxWorkersPerNode = 1
	f.sp.st.Workers["busy"] = &Worker{Name: "busy", Status: "working"}
	human, no := true, false
	msg := extproto.Message{ID: "ask-member", ChatID: "oc_group", ChatKind: chatGroup, Thread: "member-topic", Sender: "member", Owner: &no, OtherMention: &no, HumanSender: &human, Text: "/ai test"}
	botReceive(t, f.account, msg)
	c, ok := f.h.store.conv(convID(larkxID, msg.ChatID))
	if !ok || len(f.sp.st.Triggers) != 1 {
		t.Fatal("missing member request")
	}
	req := f.sp.st.Triggers[0]
	if servesOwner(c, req) {
		t.Fatal("member request inherited the owner session")
	}
	f.h.startConvWorker(c, msg.Thread, Worker{}, req, larkBotRoute{})
	if req.Status != "queued" || req.ConvCapacitySince.IsZero() {
		t.Fatal("group request did not wait for capacity")
	}
	now := req.ConvCapacitySince.Add(convCapacityNoticeDelay)
	f.sp.nowFn = func() time.Time { return now }
	tickFully(t, f.sp)
	waitFor(t, "member queue notice", func() bool {
		f.sp.mu.Lock()
		defer f.sp.mu.Unlock()
		return req.ConvCapacityNotified && len(f.sends) > 0
	})
	sent := <-f.sends
	if sent.Chat != msg.ChatID || sent.ReplyTo != msg.ID || sent.ReplyMode != "comment" || !strings.HasPrefix(sent.Text, convCapacityWaitingText) {
		t.Fatal("member notice did not follow the original topic")
	}
}
