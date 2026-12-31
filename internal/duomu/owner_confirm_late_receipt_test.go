package duomu

import (
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// bookLate makes the hub's record of a delivered answer later than the owner's next message.
func (f *ownerConfirmFixture) bookLate(answer string) {
	f.t.Helper()
	o := f.h.store.out(answer)
	o.State, o.DoneAt = extproto.DeliverySent, time.Now().Add(20*time.Second)
	if err := f.h.store.putOut(o); err != nil {
		f.t.Fatal(err)
	}
}

func TestOwnerConfirmLateReceiptQuoted(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	_, c := f.confirming()
	f.bookLate(c.Answer)
	next := f.receives(true, "/ai 确认", func(in *incomingMsg) { in.LarkMessage.QuotedID = "sent_1" })
	if len(next.OwnerApproved) != 1 {
		t.Fatalf("approved %d, want the quoted action", len(next.OwnerApproved))
	}
}

func TestOwnerConfirmLateReceiptTwoAnswers(t *testing.T) {
	for _, tc := range []struct{ name, quoted, want string }{
		{"bare", "", ""},
		{"quotes the late one", "sent_2", "B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwnerConfirmFixture(t)
			requests := []*Trigger{f.says(true, "/ai A"), f.says(true, "/ai B")}
			for i, r := range requests {
				f.asksFirst(assistantFor(r), "send_message", map[string]any{"chat": "elsewhere", "text": []string{"A", "B"}[i]})
			}
			for _, r := range requests {
				f.answer(r)
			}
			f.bookLate(f.pending()[1].Answer)
			next := f.receives(true, "/ai 确认", func(in *incomingMsg) { in.LarkMessage.QuotedID = tc.quoted })
			got := ""
			for _, c := range next.OwnerApproved {
				got += c.Args["text"].(string)
			}
			if got != tc.want {
				t.Errorf("approved %q, want %q", got, tc.want)
			}
			if left := f.pending(); len(left) != 2 {
				t.Errorf("%d actions left, want both kept", len(left))
			}
		})
	}
}
