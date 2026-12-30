package duomu

import (
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

// stopsWhileRunning has the owner call the call off once the hub took it and
// the connector has it, and the connector then answer with refuses.
func (d *directConfirm) stopsWhileRunning(refuses error, also ...string) *Trigger {
	d.t.Helper()
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	approved := d.approves()
	d.beforeRun = func() {
		d.says(true, "/ai 先别发")
		for _, text := range also {
			d.says(true, text)
		}
		d.refuses = refuses
	}
	d.h.runOwnerConfirms(approved.Thread, approved.ID)
	d.refuses = nil
	return approved
}

// Called off while under way, a call that never went out never does, however
// the hub comes back to it.
func TestOwnerConfirmStopWhileNotConnected(t *testing.T) {
	for name, back := range map[string]func(*directConfirm){
		"reconnects": func(d *directConfirm) { d.h.run(larkxID).refreshStatus(d.t.Context()) },
		"restarts":   func(d *directConfirm) { d.restarts() },
		"resumes repeatedly": func(d *directConfirm) {
			for range 3 {
				d.h.resumeOwnerConfirms()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDirectConfirm(t)
			approved := d.stopsWhileRunning(extproto.Errorf(errNotConnected, "飞书没有连上"))
			if got := d.request(approved.Ref); got.Status != triggerStatusHeld || len(d.replies) != 0 {
				t.Fatalf("did not wait for the connector: %+v", got)
			}
			back(d)
			reply := d.waitReply()
			if !strings.Contains(reply, "发消息（elsewhere群）："+ownerConfirmCanceledText) || len(d.texts()) != 0 || len(d.pending()) != 0 {
				t.Fatalf("told %q, ran %v, still approved %v", reply, d.texts(), d.pending())
			}
			d.waitStatus(approved.Ref, "delivered")
			d.restarts()
			if len(d.texts()) != 0 || len(d.replies) != 1 {
				t.Fatalf("later: ran %v, told %d times", d.texts(), len(d.replies))
			}
		})
	}
}

// Approving again right after calling it off brings nothing back, and the
// assistant cannot run it either.
func TestOwnerConfirmStopThenApproveAgain(t *testing.T) {
	d := newDirectConfirm(t)
	approved := d.stopsWhileRunning(extproto.Errorf(errNotConnected, "飞书没有连上"), "/ai 确认")
	c := approved.OwnerApproved[0]
	if rec := d.do(assistantFor(approved), c.Action, map[string]any{confirmArg: c.ID}); rec.Code == 200 {
		t.Fatalf("the assistant ran it: %s", rec.Body)
	}
	d.h.run(larkxID).refreshStatus(t.Context())
	if reply := d.waitReply(); !strings.Contains(reply, ownerConfirmCanceledText) || len(d.texts()) != 0 {
		t.Fatalf("told %q, ran %v", reply, d.texts())
	}
}

// What the connector did all the same is told as it is.
func TestOwnerConfirmStopTooLate(t *testing.T) {
	t.Run("sent", func(t *testing.T) {
		d := newDirectConfirm(t)
		d.stopsWhileRunning(nil)
		if reply := d.waitReply(); !strings.Contains(reply, "已成功") || len(d.texts()) != 1 {
			t.Fatalf("told %q, ran %v", reply, d.texts())
		}
	})
	t.Run("unclear", func(t *testing.T) {
		d := newDirectConfirm(t)
		d.stopsWhileRunning(extproto.Errorf(extproto.ErrTimeout, "no answer"))
		reply := d.waitReply()
		if !strings.Contains(reply, "结果不明") || strings.Contains(reply, "已取消") || strings.Contains(reply, "已成功") {
			t.Fatalf("told %q", reply)
		}
	})
}

// A hub that stopped with the call under way cannot tell whether it went out:
// the connector's receipt decides, never the owner's word to stop.
func TestOwnerConfirmStopAcrossARestart(t *testing.T) {
	for sent, want := range map[bool]string{true: "已成功", false: "结果不明"} {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		approved := d.approves()
		c := approved.OwnerApproved[0]
		if _, _, err := d.h.takeOwnerConfirm(c.Ext, c.Action, c.ID, &extCallerScope{OwnerThread: approved.Thread, OwnerTopic: approved.askTopic(), OwnerTurn: true}); err != nil {
			t.Fatal(err)
		}
		d.says(true, "/ai 先别发")
		d.sent[c.ID] = sent
		d.restarts()
		if reply := d.waitReply(); !strings.Contains(reply, want) || len(d.texts()) != 0 {
			t.Fatalf("sent %v: told %q, ran %v", sent, reply, d.texts())
		}
	}
}
