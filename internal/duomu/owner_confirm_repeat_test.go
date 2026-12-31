package duomu

import (
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func (d *directConfirm) replyToAnswer(id, text string) *Trigger {
	d.t.Helper()
	return d.receives(true, text, func(in *incomingMsg) { in.LarkMessage.QuotedID = id })
}

func threeWaitingAnswers(t *testing.T) *directConfirm {
	d := newDirectConfirm(t)
	requests := []*Trigger{d.says(true, "/ai A"), d.says(true, "/ai B"), d.says(true, "/ai C")}
	for i, r := range requests {
		d.asksFirst(assistantFor(r), "send_message", sendElsewhere([]string{"A", "B", "C"}[i]).args)
	}
	for _, r := range requests {
		d.answer(r)
	}
	d.waitReplies(3)
	d.forget()
	return d
}

func TestOwnerConfirmRepeatKeepsOtherAnswers(t *testing.T) {
	d := threeWaitingAnswers(t)
	d.replyToAnswer("sent_1", "/ai 确认")
	d.h.resumeOwnerConfirms()
	d.waitReplies(1)
	for id, want := range map[string]string{"sent_1": "已经处理过", "other": "请引用要确认"} {
		got := d.replyToAnswer(id, "/ai 确认")
		if got.OwnerDirect || len(got.OwnerApproved) != 0 || len(d.pending()) != 2 || !strings.Contains(got.PromptNote, want) {
			t.Fatalf("%s: pending %d, note %q", id, len(d.pending()), got.PromptNote)
		}
	}
	if !d.replyToAnswer("sent_2", "/ai 确认").OwnerDirect {
		t.Fatal("B unavailable")
	}
	d.h.resumeOwnerConfirms()
	d.waitReplies(2)
	if got := strings.Join(d.texts(), ""); got != "AB" || len(d.pending()) != 1 {
		t.Fatalf("sent %q, pending %d", got, len(d.pending()))
	}
}

func TestOwnerConfirmCancelReceiptTiming(t *testing.T) {
	for _, tc := range []struct {
		name, quote, text string
		missing           bool
	}{
		{"all late", "", "/ai 取消", false},
		{"quoted late", "sent_1", "/ai 取消", false},
		{"untriggered", "sent_1", "先别发", false},
		{"quoted missing", "sent_1", "/ai 取消", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDirectConfirm(t)
			d.twoAnswers()
			ref := d.pending()[0].Answer
			if tc.missing {
				o := d.h.store.out(ref)
				o.State, o.MessageID, o.DoneAt = extproto.DeliveryUncertain, "", time.Time{}
				if err := d.h.store.putOut(o); err != nil {
					t.Fatal(err)
				}
			} else {
				d.bookLate(ref)
			}
			next := d.replyToAnswer(tc.quote, tc.text)
			if next != nil && (!strings.Contains(next.PromptNote, "第一件") || strings.Contains(next.PromptNote, "第二件") != (tc.quote == "")) {
				t.Errorf("note %q", next.PromptNote)
			}
			d.settled = 0
			d.settle(ref, extproto.DeliverySent)
			if tc.quote == "" {
				got := d.says(true, "/ai 好的")
				d.h.resumeOwnerConfirms()
				if got.OwnerDirect || len(got.OwnerApproved) > 0 || len(d.pending()) != 0 || len(d.texts()) != 0 {
					t.Fatal("canceled calls survived")
				}
				return
			}
			if left := d.pending(); len(left) != 1 || left[0].Args["text"] != "第二件" {
				t.Fatal("wrong answer kept")
			}
			if !d.replyToAnswer("sent_2", "/ai 确认").OwnerDirect {
				t.Fatal("B unavailable")
			}
			d.h.resumeOwnerConfirms()
			d.waitReply()
			if got := strings.Join(d.texts(), ""); got != "第二件" {
				t.Fatalf("sent %q", got)
			}
		})
	}
}

func TestOwnerConfirmCancelUnknownAnswers(t *testing.T) {
	d := threeWaitingAnswers(t)
	for i, c := range d.pending() {
		o := d.h.store.out(c.Answer)
		o.State = extproto.DeliveryUncertain
		if i < 2 {
			o.MessageID = ""
		}
		if err := d.h.store.putOut(o); err != nil {
			t.Fatal(err)
		}
	}
	next := d.replyToAnswer("sent_1", "/ai 取消")
	if left := d.pending(); len(left) != 1 || left[0].Args["text"] != "C" {
		t.Fatalf("wrong answers kept: %d", len(left))
	}
	for _, want := range []string{"“A”", "“B”", "重新提"} {
		if !strings.Contains(next.PromptNote, want) {
			t.Fatalf("note %q", next.PromptNote)
		}
	}
	if strings.Contains(next.PromptNote, "“C”") {
		t.Fatal("reported C canceled")
	}
}

func TestOwnerConfirmQuotedNewRequestDropsOtherAnswers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		completed bool
	}{
		{"first pending", false},
		{"first completed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDirectConfirm(t)
			d.twoAnswers()
			if tc.completed {
				d.replyToAnswer("sent_1", "/ai 确认")
				d.h.resumeOwnerConfirms()
				d.waitReply()
				if got := strings.Join(d.texts(), ""); got != "第一件" {
					t.Fatalf("first approval ran %q", got)
				}
				d.forget()
			}
			next := d.replyToAnswer("sent_1", "/ai 请给出英文译文")
			d.answer(next)
			d.waitReply()
			if left := d.pending(); len(left) != 0 {
				t.Errorf("%d calls still waiting after a new request", len(left))
			}
			yes := d.says(true, "/ai 好的")
			approved := len(yes.OwnerApproved)
			if yes.OwnerDirect {
				d.h.runOwnerConfirms(yes.Thread, yes.ID)
				d.waitReplies(2)
			}
			if approved != 0 || len(d.texts()) != 0 {
				t.Fatalf("later yes approved %d calls, ran %v", approved, d.texts())
			}
		})
	}
}
