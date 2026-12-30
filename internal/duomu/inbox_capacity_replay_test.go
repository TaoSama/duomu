package duomu

import (
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestConvCapacityReplayAfterLongRun(t *testing.T) {
	for _, mode := range []string{"automatic-fallback", "manual-retry", "same-channel"} {
		t.Run(mode, func(t *testing.T) {
			f, req, _, msg := capacityNoticeFixture(t)
			now := req.ConvCapacitySince.Add(31 * time.Minute)
			f.sp.nowFn = func() time.Time { return now }
			req.Status = "delivered"
			req.ConvCapacityNotified = true
			req.convCapacityRetryAt = now.Add(time.Second)
			req.convCapacityNoticeRetryAt = now.Add(time.Second)
			target := convChannelTarget{Kind: "claude", Manual: mode == "manual-retry"}
			if target.Manual {
				req.Status = "failed"
				if err := f.h.sendLarkNoAnswer(req.Thread, req.ID); err != nil {
					t.Fatal(err)
				}
			}
			f.sp.mu.Lock()
			var ok bool
			if mode == "same-channel" {
				ok = f.sp.requeueConvSameChannelLocked(req, target, "test", 1)
			} else {
				ok = f.sp.requeueConvTriggerLocked(req, target, !target.Manual, false)
			}
			f.sp.mu.Unlock()
			if !ok {
				t.Fatal("requeue failed")
			}
			st, err := loadState(f.sp.db)
			if err != nil {
				t.Fatal(err)
			}
			for _, cur := range []*Trigger{req, st.trigger(req.ID)} {
				if cur == nil || cur.Status != "queued" || !cur.ConvRetried || !cur.ConvCapacitySince.IsZero() ||
					cur.ConvCapacityNotified || !cur.convCapacityRetryAt.IsZero() || !cur.convCapacityNoticeRetryAt.IsZero() {
					t.Fatal("replay kept the previous capacity wait")
				}
			}
			c, ok := f.h.store.conv(convID(larkxID, msg.ChatID))
			if !ok {
				t.Fatal("missing conversation")
			}
			f.sp.mu.Lock()
			blocked := f.sp.holdCapacityWaitLocked(req, c.ID, c.convKey(msg.Thread), false, false)
			f.sp.mu.Unlock()
			if blocked {
				t.Fatal("available replay treated as expired")
			}
			// A replay still observes recalls from the original conversation.
			f.h.store.updateMsgView(c.ID, msg.ID, inboxRecallText, &extproto.MessageView{Kind: "recalled"})
			f.sp.mu.Lock()
			blocked = f.sp.holdCapacityWaitLocked(req, c.ID, c.convKey(msg.Thread), false, false)
			f.sp.mu.Unlock()
			if !blocked || req.CancelReason != "recalled" {
				t.Fatal("replay missed recall")
			}
		})
	}
}

func TestConvCapacityFollowUpWithExistingWorker(t *testing.T) {
	f, req, _, msg := capacityNoticeFixture(t)
	now := req.ConvCapacitySince.Add(31 * time.Minute)
	f.sp.nowFn = func() time.Time { return now }
	c, ok := f.h.store.conv(convID(larkxID, msg.ChatID))
	if !ok {
		t.Fatal("missing conversation")
	}
	w := &Worker{Name: "original", Thread: req.Thread, Conv: c.convKey(msg.Thread), OwnerSession: true, Status: "working", ConvTrigger: "earlier", Kind: "claude"}
	f.sp.st.Workers[w.Name] = w
	live := map[string]liveAgent{w.Name: {Status: "working"}}
	f.sp.mu.Lock()
	routed := f.sp.routeExtensionLocked(req, live, nil, false)
	f.sp.mu.Unlock()
	if !routed || req.Status != "queued" || len(req.Targets) != 1 || req.Targets[0] != w.Name {
		t.Fatal("follow-up expired while its own worker was still handling the previous turn")
	}
	if len(f.h.store.outs("conv = ?", c.ID)) != 0 {
		t.Fatal("unexpected timeout notice")
	}
}
