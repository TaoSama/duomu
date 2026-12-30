package duomu

import (
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestOwnerConfirmReceiptTiming(t *testing.T) {
	for _, tc := range []struct{ name, receipt, quoted, note string }{
		{"normal", "sent", "sent_2", ""},
		{"late", "late", "sent_2", ""},
		{"late ambiguous", "late", "", "请引用"},
		{"missing ambiguous", "missing", "", "请引用"},
		{"missing quoted", "missing", "sent_2", "过一会儿再回一次"},
		{"missing but other known", "missing", "sent_1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDirectConfirm(t)
			d.twoAnswers()
			answer := d.pending()[1].Answer
			switch tc.receipt {
			case "late":
				d.bookLate(answer)
			case "missing":
				o := d.h.store.out(answer)
				o.State, o.MessageID, o.DoneAt = extproto.DeliveryUncertain, "", time.Time{}
				if err := d.h.store.putOut(o); err != nil {
					t.Fatal(err)
				}
			}
			confirm := func(quoted string) *Trigger {
				return d.receives(true, "/ai 确认", func(in *incomingMsg) { in.LarkMessage.QuotedID = quoted })
			}
			next := confirm(tc.quoted)
			if tc.note != "" {
				if len(next.OwnerApproved) != 0 || next.OwnerDirect || !strings.Contains(next.PromptNote, tc.note) {
					t.Fatalf("approved %d direct %v note %q", len(next.OwnerApproved), next.OwnerDirect, next.PromptNote)
				}
				if left := d.pending(); len(left) != 2 || left[0].Approved || left[1].Approved {
					t.Fatalf("lost or approved an answer: %+v", left)
				}
				if tc.receipt == "missing" {
					d.settled = 1
					d.settle(answer, extproto.DeliverySent)
				}
				next = confirm("sent_2")
			}
			want := "第二件"
			if tc.quoted == "sent_1" {
				want = "第一件"
			}
			if !next.OwnerDirect || len(next.OwnerApproved) != 1 || next.OwnerApproved[0].Args["text"] != want {
				t.Fatalf("expected direct approval of %s", want)
			}
			d.h.resumeOwnerConfirms()
			d.h.resumeOwnerConfirms()
			d.waitReply()
			if got := d.texts(); len(got) != 1 || got[0] != want {
				t.Fatalf("ran %v", got)
			}
			if left := d.pending(); len(left) != 1 || left[0].Args["text"] == want {
				t.Fatalf("wrong answer kept: %+v", left)
			}
		})
	}
}
