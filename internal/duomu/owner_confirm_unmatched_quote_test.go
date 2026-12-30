package duomu

import (
	"strings"
	"testing"
	"time"
)

func (d *directConfirm) quotes(message, text string) *Trigger {
	d.t.Helper()
	return d.receives(true, text, func(in *incomingMsg) {
		in.LarkMessage.QuotedID, in.At = message, time.Now().Add(time.Second)
	})
}

// Quoting their own yes to call it off still calls it off.
func TestOwnerConfirmCancelQuotingOwnYes(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("A"))
	if yes := d.quotes("sent_1", "/ai 确认"); len(yes.OwnerApproved) != 1 {
		t.Fatalf("approved %d", len(yes.OwnerApproved))
	}
	stop := d.quotes("own_yes", "/ai 先别发")
	if left := d.pending(); len(left) != 0 {
		t.Errorf("%d actions left after calling it off", len(left))
	}
	if stop.PromptNote == "" {
		t.Error("the owner is not told what happened")
	}
	d.h.resumeOwnerConfirms()
	time.Sleep(200 * time.Millisecond)
	if ran := d.texts(); len(ran) != 0 {
		t.Errorf("ran %v after calling it off", ran)
	}
}

// A new request about another message must not leave the old list for the next yes.
func TestOwnerConfirmOldListAfterUnrelatedRequest(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("A"))
	d.quotes("other", "/ai 这段话不太对，重新查一下")
	if next := d.quotes("", "/ai 好的"); len(next.OwnerApproved) != 0 {
		t.Errorf("approved the old list")
	}
}

// With nothing waiting, a yes to the assistant's own question is an ordinary message.
func TestOwnerConfirmOrdinaryYesAfterwards(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("A"))
	d.quotes("sent_1", "/ai 确认")
	d.h.resumeOwnerConfirms()
	d.waitReply()
	if next := d.quotes("assistant_question", "/ai 可以"); next.PromptNote != "" {
		t.Errorf("note %q", next.PromptNote)
	}
}

// Calling off a list that already ran only says so; the other keeps waiting.
func TestOwnerConfirmCancelQuotingDone(t *testing.T) {
	for _, others := range []int{1, 0} {
		d := newDirectConfirm(t)
		if others == 1 {
			d.twoAnswers()
		} else {
			d.asks("/ai 发给elsewhere群", sendElsewhere("A"))
		}
		d.quotes("sent_1", "/ai 确认")
		d.h.resumeOwnerConfirms()
		d.waitReply()
		stop := d.quotes("sent_1", "/ai 取消")
		if left := d.pending(); len(left) != others {
			t.Errorf("%d others: %d actions left", others, len(left))
		}
		if !strings.Contains(stop.PromptNote, "已经执行过") {
			t.Errorf("%d others: note %q does not say it is done", others, stop.PromptNote)
		}
	}
}

// What was called off is named the way the owner knows it, not by its call.
func TestOwnerConfirmCancelNamesTheCalls(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", directCall{"send_images", map[string]any{"chat": "elsewhere", "paths": "/tmp/a.png"}})
	note := d.quotes("sent_1", "/ai 取消").PromptNote
	if !strings.Contains(note, "发图片") || !strings.Contains(note, "elsewhere群") || strings.Contains(note, "send_images") {
		t.Errorf("note %q", note)
	}
}
