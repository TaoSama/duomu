package duomu

import (
	"strings"
	"testing"
)

// twoAnswers has the owner ask twice in a row, and the assistant answer each
// with its own list to approve.
func (d *directConfirm) twoAnswers() {
	d.t.Helper()
	first := d.says(true, "/ai 发给elsewhere群")
	second := d.says(true, "/ai 发到elsewhere群")
	d.asksFirst(assistantFor(first), "send_message", sendElsewhere("第一件").args)
	d.asksFirst(assistantFor(second), "send_message", sendElsewhere("第二件").args)
	d.answer(first)
	d.answer(second)
	waitFor(d.t, "both lists shown", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return len(d.replies) == 2 })
	d.forget()
}

// A yes that quotes neither list cannot tell which one it is for.
func TestOwnerConfirmOneYesForTwoAnswers(t *testing.T) {
	d := newDirectConfirm(t)
	d.twoAnswers()
	got := d.request(d.arrives("/ai 确认"))
	if got.OwnerDirect || len(got.OwnerApproved) != 0 || got.Status != "queued" {
		t.Fatalf("approved %d calls, direct %v, %s", len(got.OwnerApproved), got.OwnerDirect, got.Status)
	}
	if len(d.texts()) != 0 || len(d.pending()) != 2 {
		t.Fatalf("ran %v, still waiting %d", d.texts(), len(d.pending()))
	}
	for _, c := range d.pending() {
		if c.Approved {
			t.Errorf("%s approved", c.ID)
		}
	}
}

// Quoting one list approves that one only.
func TestOwnerConfirmQuotesOneOfTwoAnswers(t *testing.T) {
	for quoted, want := range map[string]string{"sent_1": "第一件", "sent_2": "第二件"} {
		d := newDirectConfirm(t)
		d.twoAnswers()
		d.receives(true, "/ai 确认", func(in *incomingMsg) { in.LarkMessage.QuotedID = quoted })
		d.h.resumeOwnerConfirms()
		reply := d.waitReply()
		if got := strings.Join(d.texts(), ""); got != want || !strings.Contains(reply, "已成功") {
			t.Fatalf("quoting %s ran %q, told %q", quoted, got, reply)
		}
		if left := d.pending(); len(left) != 1 || left[0].Args["text"] == want {
			t.Errorf("quoting %s left %+v", quoted, left)
		}
	}
}

// One list with several calls is approved at once, by any plain yes.
func TestOwnerConfirmPlainYesForOneAnswer(t *testing.T) {
	for _, yes := range []string{"/ai 确认", "/ai 发吧", "/ai 好的", "/ai 可以，发", "/ai ok"} {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("甲"), sendElsewhere("乙"))
		d.arrives(yes)
		d.waitReply()
		if got := strings.Join(d.texts(), ""); got != "甲乙" {
			t.Errorf("%q ran %q", yes, got)
		}
	}
}

// Every word has to be read; a destination given by its own name or id counts
// whatever words that name holds.
func TestOwnerConfirmReadsOneDestination(t *testing.T) {
	places := []string{"oc_rd", "研发和通知群"}
	for text, goesOn := range map[string]bool{
		"发给项目群后通知财务群": true,
		"发到甲群也发到乙群":   true,
		"发给项目群和财务群":   true,
		"发给项目群跟财务群":   true,
		"发到项目群再转给财务群": true,
		"通知项目群和老板":    true,
		"发给项目群关掉工单":   true,
		"发给研发和通知群":    false,
		"发到 oc_rd":    false,
		"发给项目群":       true, // not its name
		"发到项目组吧":      true,
		"通知研发和通知群一下":  false,
	} {
		if got := confirmRequestGoesOn("send_message", text, places); got != goesOn {
			t.Errorf("%q: goes on %v, want %v", text, got, goesOn)
		}
	}
	// Named exactly, the second target still shows.
	for text, goesOn := range map[string]bool{
		"发给项目群后通知财务群": true, "发给项目群和财务群": true, "发给小王后抄给项目群": true, "发给项目群抄送财务群": true,
		"发给项目群": false, "发到项目群吧": false, "通知项目群一下": false, "发给 oc_p": false,
	} {
		if got := confirmRequestGoesOn("send_message", text, []string{"oc_p", "项目群"}); got != goesOn {
			t.Errorf("to 项目群, %q: goes on %v, want %v", text, got, goesOn)
		}
	}
}

// How the owner may answer one list, and whether the hub runs it then.
func TestOwnerConfirmReplies(t *testing.T) {
	// TestOwnerApproves has the words themselves.
	for reply, direct := range map[string]bool{
		"确认": true, "好的，发出去吧": false, "确认？": false, "同意👍": false, "已发": false, "可以啊": true,
	} {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		id := d.arrives("/ai " + reply)
		if !direct {
			if got := d.request(id); got.OwnerDirect || got.Status != "queued" || len(got.OwnerApproved) != 0 || len(d.texts()) != 0 {
				t.Errorf("%q: run by the hub %v, %s, approved %d, sent %v", reply, got.OwnerDirect, got.Status, len(got.OwnerApproved), d.texts())
			}
			continue
		}
		// Nobody plays the assistant here, so only the hub can finish it, and it
		// may have done so already.
		d.waitReply()
		d.waitStatus(id, "delivered")
		if len(d.texts()) != 1 {
			t.Errorf("%q: sent %v", reply, d.texts())
		}
	}
}
