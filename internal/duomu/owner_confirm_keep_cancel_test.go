package duomu

import (
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Saying yes twice to one answer must not call off the other.
func TestOwnerConfirmRepeatedYesKeepsOthers(t *testing.T) {
	d := newDirectConfirm(t)
	d.twoAnswers()
	yes := func() *Trigger {
		return d.receives(true, "/ai 确认", func(in *incomingMsg) { in.LarkMessage.QuotedID = "sent_1" })
	}
	if first := yes(); len(first.OwnerApproved) != 1 {
		t.Fatalf("approved %d, want the quoted one", len(first.OwnerApproved))
	}
	d.h.resumeOwnerConfirms()
	d.waitReply()
	if again := yes(); len(again.OwnerApproved) != 0 {
		t.Errorf("approved %d on the second yes", len(again.OwnerApproved))
	}
	if left := d.pending(); len(left) != 1 || left[0].Args["text"] != "第二件" || left[0].Approved {
		t.Errorf("left %+v, want the other one still waiting", left)
	}
	if ran := d.texts(); len(ran) != 1 {
		t.Errorf("ran %v, want one", ran)
	}
}

// Calling it off counts even before the hub has booked the receipt.
func TestOwnerConfirmCancelBeforeReceipt(t *testing.T) {
	for _, state := range []string{extproto.DeliverySent, extproto.DeliveryUncertain} {
		t.Run(state, func(t *testing.T) {
			f := newOwnerConfirmFixture(t)
			_, c := f.confirming()
			o := f.h.store.out(c.Answer)
			o.State, o.DoneAt = state, time.Now()
			if state != extproto.DeliverySent {
				o.MessageID = ""
			}
			if err := f.h.store.putOut(o); err != nil {
				t.Fatal(err)
			}
			f.receives(true, "/ai 算了，不要发了", func(in *incomingMsg) { in.At = time.Now().Add(-10 * time.Second) })
			if left := f.pending(); len(left) != 0 {
				t.Errorf("%d actions left after calling it off", len(left))
			}
			next := f.receives(true, "/ai 好的", func(in *incomingMsg) { in.At = time.Now().Add(2 * time.Second) })
			if len(next.OwnerApproved) != 0 {
				t.Errorf("approved %d after calling it off", len(next.OwnerApproved))
			}
		})
	}
}
