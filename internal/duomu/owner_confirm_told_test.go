package duomu

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const toldResults = "按你的确认处理完了。\n\n发消息（elsewhere群）：已成功"

func (d *directConfirm) failReplies(errs ...error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.replyFails = append(d.replyFails, errs...)
}

// replyTexts are the replies that got out, without their footers.
func (d *directConfirm) replyTexts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, r := range d.replies {
		out = append(out, strings.TrimSuffix(r.Text, "\n\n"+r.Footer))
	}
	return out
}

func (d *directConfirm) waitReplyTexts(want ...string) {
	d.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if slices.Equal(d.replyTexts(), want) {
			return
		}
	}
	d.mu.Lock()
	tried := slices.Clone(d.tried)
	d.mu.Unlock()
	d.t.Fatalf("replies %q, want %q; tried %q", d.replyTexts(), want, tried)
}

// told is the send that tells the owner of request now.
func (d *directConfirm) told(message string) *OutboxItem {
	d.t.Helper()
	var o *OutboxItem
	waitFor(d.t, "the results queued", func() bool {
		o = d.h.store.out(d.request(message).OwnerTold)
		return o != nil
	})
	return o
}

// stuck keeps the results' send waiting, then has it refused.
func (d *directConfirm) refuseLater(o *OutboxItem) {
	d.t.Helper()
	o = d.h.store.out(o.Ref)
	if o.State != outPending {
		d.t.Fatalf("the results are %s, not waiting", o.State)
	}
	o.State, o.Reason = extproto.DeliveryFailed, "飞书拒收"
	if _, err := d.h.settleOutboxTransition(o, outPending); err != nil {
		d.t.Fatal(err)
	}
}

var (
	errRefusedReply = extproto.Errorf(extproto.ErrCannotSend, "飞书拒收")
	errStuckReply   = extproto.Errorf(extproto.ErrNotReady, "还在连")
)

// The task goes on; the results' send is stuck while the assistant answers,
// then refused: they are sent again after its answer, whatever it said.
func TestOwnerConfirmResultsRefusedAfterTheAnswer(t *testing.T) {
	for answer, want := range map[string][]string{
		"工单已关闭":          {"工单已关闭", toldResults},
		ownerNothingLeft: {toldResults}, // it stood for the answer
	} {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群，然后把工单关了", sendElsewhere("一"))
		d.failReplies(errStuckReply)
		id := d.arrives("/ai 确认")
		got := d.waitStatus(id, "queued")
		told := d.told(id)
		waitFor(t, "the send tried", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.sends > 0 })
		if _, err := d.h.sendOut(got.Thread, answer, extproto.KindAnswer, runInfo{}, got.ID); err != nil {
			t.Fatal(err)
		}
		d.waitReplyTexts(want[:len(want)-1]...) // the answer is out, and sendOut only queues it
		d.refuseLater(told)
		d.waitReplyTexts(want...)
		if len(d.texts()) != 1 {
			t.Fatalf("%q: ran %v", answer, d.texts())
		}
	}
}

// Refused before the answer: sent again at once, and the answer adds what is
// new or stands on it.
func TestOwnerConfirmResultsRefusedBeforeTheAnswer(t *testing.T) {
	for answer, want := range map[string][]string{
		ownerNothingLeft:                          {toldResults},
		toldResults + "\n\n表也收齐了":                 {toldResults, toldResults + "\n\n表也收齐了"}, // said again, as after any send that got out
		"表收齐了，共 12 份\n「" + ownerNothingLeft + "」": {toldResults, "表收齐了，共 12 份\n「" + ownerNothingLeft + "」"},
	} {
		d := newDirectConfirm(t)
		d.asks("/ai 整理一下，发给elsewhere群", sendElsewhere("一"))
		d.failReplies(errRefusedReply)
		got := d.waitStatus(d.arrives("/ai 确认"), "queued")
		d.waitReplyTexts(toldResults)
		prompt := d.sp.deliveryPrompt("w", "duomu", []*Trigger{&got}, larkDelivery{}, false, 1)
		if !strings.Contains(prompt, "Duomu will send the results above to the owner.") {
			t.Fatalf("the assistant got\n%s", prompt)
		}
		if _, err := d.h.sendOut(got.Thread, answer, extproto.KindAnswer, runInfo{}, got.ID); err != nil {
			t.Fatal(err)
		}
		d.waitReplyTexts(want...)
	}
}

// Never queued: the answer carries them.
func TestOwnerConfirmResultsNeverQueued(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 整理一下，发给elsewhere群", sendElsewhere("一"))
	d.failReplies(errStuckReply)
	id := d.arrives("/ai 确认")
	got := d.waitStatus(id, "queued")
	d.told(id)
	if err := d.h.saveOwnerConfirms(got.ID, func(t *Trigger) { t.OwnerTold = "" }); err != nil {
		t.Fatal(err)
	}
	if _, err := d.h.sendOut(got.Thread, ownerNothingLeft, extproto.KindAnswer, runInfo{}, got.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the answer", func() bool { return slices.Contains(d.replyTexts(), toldResults) })
}

// Nothing goes on: the hub's own answer, refused, is sent again, also across a restart.
func TestOwnerConfirmResultsWithNothingAfter(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		d.failReplies(errRefusedReply)
		d.arrives("/ai 确认")
		d.waitReplyTexts(toldResults)
	})
	t.Run("across a restart", func(t *testing.T) {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		d.failReplies(errStuckReply)
		id := d.arrives("/ai 确认")
		d.waitStatus(id, "delivered")
		told := d.told(id)
		d.restarts()
		d.refuseLater(told)
		d.waitReplyTexts(toldResults)
	})
}

// Sending them again runs nothing again, and happens once: refused twice,
// they stay refused, as the inbox shows.
func TestOwnerConfirmResultsSentAgainOnce(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	d.failReplies(errRefusedReply, errRefusedReply)
	id := d.arrives("/ai 确认")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		d.mu.Lock()
		n, tried := d.sends, slices.Clone(d.tried)
		d.mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tried %q", tried)
		}
	}
	again := d.told(id)
	waitFor(t, "the second refused", func() bool { return d.h.store.out(again.Ref).State == extproto.DeliveryFailed })
	first := ""
	for _, o := range d.h.store.outs(`conv = ?`, convID(larkxID, "group")) {
		if o.Trigger == d.request(id).ID && o.Ref != again.Ref && o.State == extproto.DeliveryFailed {
			first = o.Ref
		}
	}
	for _, ref := range []string{first, again.Ref} {
		d.h.retellOwnerConfirms(d.request(id).ID, ref)
	}
	d.h.resumeOwnerConfirms()
	d.mu.Lock()
	sends := d.sends
	d.mu.Unlock()
	if first == "" || sends != 2 || len(d.texts()) != 1 {
		t.Fatalf("first %q, %d tries %q, ran %v", first, sends, d.tried, d.texts())
	}
	last, err := d.h.store.inboxLastOuts(t.Context(), []string{convID(larkxID, "group")})
	if err != nil {
		t.Fatal(err)
	}
	if o := last[convID(larkxID, "group")]; o == nil || o.Ref != again.Ref || o.State != extproto.DeliveryFailed {
		t.Errorf("the inbox shows %+v", o)
	}
}
