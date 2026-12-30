package duomu

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func capacityNoticeFixture(t *testing.T) (*botTestFixture, *Trigger, *extRun, extproto.Message) {
	t.Helper()
	f := newBotTestFixture(t)
	f.openGroup(t)
	mine, other := true, false
	msg := extproto.Message{ID: "ask", ChatID: "oc_group", ChatKind: chatGroup, Thread: "root", Owner: &mine, HumanSender: &mine, OtherMention: &other, Sender: "you", Text: "/ai question"}
	botReceive(t, f.account, msg)
	if len(f.sp.st.Triggers) != 1 {
		t.Fatalf("triggers=%d", len(f.sp.st.Triggers))
	}
	req := f.sp.st.Triggers[0]
	if topicOf(req.Thread) != msg.Thread || req.Status != "queued" {
		t.Fatalf("thread=%s status=%s", req.Thread, req.Status)
	}
	f.sp.mu.Lock()
	saved := f.sp.updateDeliveryLocked([]*Trigger{req}, nil, func(t *Trigger) { t.ConvCapacitySince = time.Now() })
	f.sp.mu.Unlock()
	if !saved {
		t.Fatal("save capacity timestamp")
	}
	f.h.mu.Lock()
	r := f.h.runs[larkxID]
	delete(f.h.runs, larkxID) // enqueue offline; drive retries synchronously
	f.h.mu.Unlock()
	return f, req, r, msg
}

func TestCapacityNoticeDelivery(t *testing.T) {
	for _, suppress := range []bool{false, true} {
		t.Run(map[bool]string{false: "with-footer", true: "no-footer"}[suppress], func(t *testing.T) {
			f, req, run, msg := capacityNoticeFixture(t)
			f.h.cat[larkxID].Contributes.Channel.NoFooter = suppress
			for i, terminal := range []bool{false, true} {
				text := convCapacityWaitingText
				if terminal {
					text = convCapacityExpiredText
				}
				if err := f.h.sendCapacityNotice(req.Thread, req.ID, text, terminal); err != nil {
					t.Fatal(err)
				}
				st, err := loadState(f.sp.db)
				if err != nil {
					t.Fatal(err)
				}
				f.sp.st, req = st, st.trigger(req.ID)
				if terminal {
					req.Status, req.CancelReason = "ignored", "capacity-timeout"
				}
				if err := f.h.sendCapacityNotice(req.Thread, req.ID, text, terminal); err != nil {
					t.Fatal(err)
				}
				f.h.retryPendingSends(run)
				f.h.retryPendingSends(run)
				if n := len(f.sends); n != 1 {
					t.Fatalf("sent %d instead of once", n)
				}
				s := <-f.sends
				if !suppress && s.Footer != "🤖 AI 代答，仅供参考" {
					t.Fatalf("unexpected run metadata in capacity footer: %q", s.Footer)
				}
				if s.Kind != extproto.KindProgress || s.Chat != msg.ChatID || s.ReplyTo != msg.ID || s.ReplyMode != "comment" || (s.Footer == "") != suppress || !strings.HasSuffix(s.Text, s.Footer) || strings.TrimSpace(strings.TrimSuffix(s.Text, s.Footer)) != text {
					t.Fatalf("unexpected notice: %+v", s)
				}
				echo := msg
				echo.ID, echo.Text = "om_"+s.Ref, s.Text
				botReceive(t, f.account, echo)
				if len(f.sp.st.Triggers) != 1 {
					t.Fatal("notice echo created another trigger")
				}
				if got := len(f.h.store.outs("conv = ?", convID(larkxID, msg.ChatID))); got != i+1 {
					t.Fatalf("outbox size=%d", got)
				}
			}
			if _, err := f.h.sendOut(req.Thread, "late answer", extproto.KindAnswer, runInfo{}, req.ID); err == nil {
				t.Fatal("accepted real answer after timeout")
			}
		})
	}
}

func TestCapacityNoticeRecall(t *testing.T) {
	for _, before := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-retry", true: "before-queue"}[before], func(t *testing.T) {
			f, req, run, msg := capacityNoticeFixture(t)
			recall := func() {
				msg.View = &extproto.MessageView{Kind: "recalled"}
				botReceive(t, f.account, msg)
			}
			if before {
				recall()
			}
			for _, terminal := range []bool{false, true} {
				if err := f.h.sendCapacityNotice(req.Thread, req.ID, "notice", terminal); err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.h.sendOut(req.Thread, "answer", extproto.KindAnswer, runInfo{}, req.ID)
			if (err != nil) != before {
				t.Fatalf("before=%t answer error=%v", before, err)
			}
			n := len(f.h.store.pendingOutsFor(larkxID))
			if before && n != 0 || !before && n != 3 {
				t.Fatalf("queued=%d before=%t", n, before)
			}
			if !before {
				recall()
			}
			f.h.retryPendingSends(run)
			if len(f.sends) > 0 || len(f.h.store.pendingOutsFor(larkxID)) > 0 {
				t.Fatal("recalled request still has a live send")
			}
		})
	}
}

func TestCapacityNoticeThenAnswer(t *testing.T) {
	f, req, run, _ := capacityNoticeFixture(t)
	if err := f.h.sendCapacityNotice(req.Thread, req.ID, convCapacityWaitingText, false); err != nil {
		t.Fatal(err)
	}
	f.h.retryPendingSends(run)
	if len(f.sends) != 1 || (<-f.sends).Kind != extproto.KindProgress {
		t.Fatal("missing waiting notice")
	}
	req.Status = "delivered"
	req.WaitForConvWorker = false // rely on the capacity marker alone
	if _, err := f.h.sendOut(req.Thread, "answer", extproto.KindAnswer, runInfo{}, req.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.sendOut(req.Thread, "duplicate", extproto.KindAnswer, runInfo{}, req.ID); !errors.Is(err, errDuplicateTriggerReply) {
		t.Fatalf("second answer error=%v", err)
	}
	f.h.retryPendingSends(run)
	if len(f.sends) != 1 || (<-f.sends).Kind != extproto.KindAnswer {
		t.Fatal("expected one real answer")
	}
	if err := f.h.sendLarkNoAnswer(req.Thread, req.ID); err != nil {
		t.Fatal(err)
	}
	if len(f.h.store.pendingOutsFor(larkxID)) != 0 {
		t.Fatal("terminal notice queued after answer")
	}
}

func TestCapacityNoticeObsoleteAfterReconnect(t *testing.T) {
	for _, reason := range []string{"delivered", "capacity-timeout"} {
		t.Run(reason, func(t *testing.T) {
			f, req, run, _ := capacityNoticeFixture(t)
			if err := f.h.sendCapacityNotice(req.Thread, req.ID, convCapacityWaitingText, false); err != nil {
				t.Fatal(err)
			}
			if reason == "capacity-timeout" {
				if _, err := f.h.sendOut(req.Thread, "stale", extproto.KindAnswer, runInfo{}, req.ID); err != nil {
					t.Fatal(err)
				}
				req.Status, req.CancelReason = "ignored", reason
			} else {
				req.Status = reason
			}
			f.h.retryPendingSends(run)
			if len(f.sends) > 0 || len(f.h.store.pendingOutsFor(larkxID)) > 0 {
				t.Fatal("stale outbox item survived reconnect")
			}
		})
	}
}

func TestCapacityNoticeCustomFooter(t *testing.T) {
	f, req, run, _ := capacityNoticeFixture(t)
	f.sp.st.Settings.ExtFooter = "系统提示 | {agent} | {model} | {elapsed}"
	f.sp.nowFn = func() time.Time { return req.At.Add(convCapacityTimeout) }
	if err := f.h.sendCapacityNotice(req.Thread, req.ID, convCapacityExpiredText, true); err != nil {
		t.Fatal(err)
	}
	f.h.retryPendingSends(run)
	if len(f.sends) != 1 {
		t.Fatalf("sent %d notices", len(f.sends))
	}
	if s := <-f.sends; s.Footer != "系统提示" || s.Text != convCapacityExpiredText+"\n\n系统提示" {
		t.Fatalf("unexpected custom capacity footer: %+v", s)
	}
}
