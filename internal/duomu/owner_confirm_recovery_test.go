package duomu

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// approves files the owner's yes without running it, as if the hub stopped there.
// It returns a copy: the hub writes the request itself once it runs the calls.
func (d *directConfirm) approves() *Trigger {
	d.t.Helper()
	approved := d.request(d.says(true, "/ai 确认").Ref)
	if !approved.OwnerDirect || approved.Status != triggerStatusHeld {
		d.t.Fatalf("the hub did not take it: %+v", approved)
	}
	return &approved
}

func (d *directConfirm) restarts() {
	d.t.Helper()
	st, err := loadState(d.sp.db)
	if err != nil {
		d.t.Fatal(err)
	}
	d.sp.mu.Lock()
	d.sp.st = st
	d.sp.recoverHeldSelfMentionTriggers()
	d.sp.mu.Unlock()
	d.h.run(larkxID).refreshStatus(d.t.Context())
	d.h.resumeOwnerConfirms()
}

func TestOwnerConfirmSurvivesARestart(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"), sendElsewhere("二"), sendElsewhere("三"))
	approved := d.approves()
	// The hub stopped with the first call taken and received, the second taken and nothing known.
	scope := &extCallerScope{OwnerThread: approved.Thread, OwnerTopic: approved.askTopic(), OwnerTurn: true}
	for _, c := range approved.OwnerApproved[:2] {
		if _, _, err := d.h.takeOwnerConfirm(c.Ext, c.Action, c.ID, scope); err != nil {
			t.Fatal(err)
		}
	}
	d.sent[approved.OwnerApproved[0].ID] = true
	d.restarts()
	reply := d.waitReply()
	if got := d.texts(); len(got) != 0 {
		t.Fatalf("ran %v past a call nobody knows about", got)
	}
	if lines := strings.Split(reply, "\n"); !strings.Contains(lines[2], "已成功") || !strings.Contains(lines[3], "结果不明") ||
		!strings.Contains(lines[4], "没有执行。原因：前面的发消息（elsewhere群）“二”结果不明") {
		t.Errorf("told %q", reply)
	}
	if !d.ours("m") {
		t.Error("the message its receipt named was not known by its id")
	}
	d.waitStatus(approved.Ref, "delivered")
	d.restarts()
	if len(d.texts()) != 0 || len(d.replies) != 1 {
		t.Errorf("a second restart ran it again: %v, told %d times", d.texts(), len(d.replies))
	}
}

// scripts/deploy_fleet.py restarts the hub while a call waits for the owner's answer.
func TestOwnerConfirmCanBeAnsweredAfterARestart(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	before := d.pending()
	d.restarts()
	if after := d.pending(); len(before) != 1 || !reflect.DeepEqual(after, before) || len(d.texts()) != 0 || len(d.replies) != 0 {
		t.Fatalf("had %+v, kept %+v, ran %v, told %v", before, after, d.texts(), d.replies)
	}
	d.approves()
	d.h.resumeOwnerConfirms()
	if reply := d.waitReply(); !strings.Contains(reply, "已成功") || strings.Join(d.texts(), "") != "一" {
		t.Fatalf("told %q, ran %v", reply, d.texts())
	}
}

// The other hub may have run it before this one took over.
func TestOwnerConfirmNeverRunsAfterAFailover(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	approved := d.approves()
	d.sp.mu.Lock()
	d.sp.triggerInMemoryLocked(approved.ID).OwnerEpoch++
	d.sp.mu.Unlock()
	d.h.resumeOwnerConfirms()
	if reply := d.waitReply(); !strings.Contains(reply, "结果不明") || len(d.texts()) != 0 || len(d.pending()) != 0 {
		t.Fatalf("told %q, ran %v, left %v", reply, d.texts(), d.pending())
	}
}

func TestOwnerConfirmWaitsForFeishu(t *testing.T) {
	for name, st := range map[string]extproto.Status{
		"signed out":   {State: extproto.StateNotSignedIn},
		"restoring":    {State: extproto.StateOK, SyncState: extproto.SyncPending},
		"connecting":   {State: extproto.StateOK, AccountID: "feishu:u1", SyncState: extproto.SyncPending},
		"disconnected": {State: extproto.StateOK, AccountID: "feishu:u1", SyncState: extproto.SyncDisconnected},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDirectConfirm(t)
			d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
			approved := d.approves()
			r := d.h.run(larkxID)
			r.rememberStatus(st, time.Now())
			d.h.resumeOwnerConfirms()
			d.h.runOwnerConfirms(approved.Thread, approved.ID)
			if got := d.request(approved.Ref); got.Status != triggerStatusHeld || len(got.OwnerApproved) != 1 || len(d.texts()) != 0 || d.checked != 0 {
				t.Fatalf("ran before it was through: %+v", got)
			}
			r.refreshStatus(t.Context()) // it is now, and that alone sets it off
			if reply := d.waitReply(); !strings.Contains(reply, "已成功") || len(d.texts()) != 1 {
				t.Fatalf("told %q, ran %v once it was through", reply, d.texts())
			}
		})
	}
}

// The hub's view of the connection may lag. Only the connector's own word that
// it did nothing keeps the call waiting; anything vaguer is never tried again.
func TestOwnerConfirmRetriesOnlyWhatDidNotStart(t *testing.T) {
	for code, waits := range map[string]bool{
		errNotConnected:          true,
		extproto.ErrNotRunning:   true,
		extproto.ErrNotReady:     false,
		extproto.ErrNotSignedIn:  false,
		extproto.ErrTimeout:      false,
		extproto.ErrUncertain:    false,
		"something_else_in_time": false,
	} {
		t.Run(code, func(t *testing.T) {
			d := newDirectConfirm(t)
			d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
			approved := d.approves()
			d.refuses = extproto.Errorf(code, "飞书正在启动连接")
			d.h.runOwnerConfirms(approved.Thread, approved.ID)
			d.refuses = nil
			if !waits {
				if reply := d.waitReply(); !strings.Contains(reply, "结果不明") || len(d.pending()) != 0 {
					t.Fatalf("told %q, still approved %v", reply, d.pending())
				}
				d.restarts()
				if len(d.texts()) != 0 {
					t.Fatalf("tried again: %v", d.texts())
				}
				return
			}
			if got := d.request(approved.Ref); got.Status != triggerStatusHeld || len(d.pending()) != 1 || len(d.replies) != 0 {
				t.Fatalf("gave up on it: %+v", got)
			}
			d.h.run(larkxID).refreshStatus(t.Context())
			if reply := d.waitReply(); !strings.Contains(reply, "已成功") || len(d.texts()) != 1 {
				t.Fatalf("told %q, ran %v", reply, d.texts())
			}
		})
	}
}

// What the owner approved as one account never goes out as another.
func TestOwnerConfirmStaysWithItsAccount(t *testing.T) {
	for name, meet := range map[string]func(*directConfirm, *Trigger){
		"before it ran":     func(d *directConfirm, a *Trigger) { d.h.runOwnerConfirms(a.Thread, a.ID) },
		"across a restart":  func(d *directConfirm, a *Trigger) { d.restarts() },
		"the hub knows too": func(d *directConfirm, a *Trigger) { d.h.run(larkxID).refreshStatus(d.t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			d := newDirectConfirm(t)
			d.asks("/ai 发给elsewhere群", sendElsewhere("一"), sendElsewhere("二"))
			approved := d.approves()
			d.account = "feishu:u2"
			d.reads = func() error { return extproto.Errorf(extproto.ErrMessageNotFound, "这个账号看不到") }
			meet(d, approved)
			reply := d.waitReply()
			if strings.Count(reply, "没有执行。原因：飞书本人账号已变更") != 2 || len(d.texts()) != 0 || len(d.pending()) != 0 {
				t.Fatalf("told %q, ran %v, still approved %v", reply, d.texts(), d.pending())
			}
			d.account = "feishu:u1" // back again: it is over all the same
			d.restarts()
			if len(d.texts()) != 0 {
				t.Fatalf("ran %v later", d.texts())
			}
		})
	}
}

func TestOwnerConfirmCalledOffBeforeItRuns(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	approved := d.approves()
	d.says(true, "/ai 先别发")
	d.h.runOwnerConfirms(approved.Thread, approved.ID)
	if reply := d.waitReply(); !strings.Contains(reply, "："+ownerConfirmCanceledText) || len(d.texts()) != 0 {
		t.Fatalf("told %q, ran %v", reply, d.texts())
	}
}

func TestOwnerConfirmSendsTheFilesTheOwnerSaw(t *testing.T) {
	for _, action := range []string{"send_images", "send_files"} {
		for _, changed := range []bool{false, true} {
			d := newDirectConfirm(t)
			d.asks("/ai 把文件发给elsewhere群", directCall{action, map[string]any{"chat": "elsewhere", "paths": "/tmp/a.png"}})
			if changed {
				d.digest = "d2"
			}
			d.arrives("/ai 确认")
			reply := d.waitReply()
			if changed {
				if !strings.Contains(reply, "没有执行。原因：文件内容在确认之后变了") || len(d.calls) != 0 {
					t.Errorf("%s changed: told %q, ran %+v", action, reply, d.calls)
				}
				continue
			}
			// The send itself carries the digests: nothing is checked apart from it.
			if len(d.calls) != 1 || d.calls[0].Name != action || d.checked != 1 {
				t.Errorf("%s: ran %+v", action, d.calls)
			}
		}
	}
}

// A connector that cannot check, when asked or by the time it is approved, runs
// nothing for the hub: the assistant does, as before.
func TestOwnerConfirmLeavesUncheckedCallsToTheAssistant(t *testing.T) {
	for _, oldWhenAsked := range []bool{true, false} {
		d := newDirectConfirm(t)
		d.old = oldWhenAsked
		d.asks("/ai 发给elsewhere群", sendElsewhere("你好"), directCall{"send_files", map[string]any{"chat": "elsewhere", "paths": "/tmp/a.pdf"}})
		d.old = true
		got := d.waitStatus(d.arrives("/ai 确认"), "queued")
		prompt := d.sp.deliveryPrompt("w", "duomu", []*Trigger{&got}, larkDelivery{}, false, 1)
		if strings.Count(prompt, confirmArg+"=") != 2 || len(d.texts()) != 0 || len(d.pending()) != 2 {
			t.Fatalf("old when asked %v: ran %v, still approved %d:\n%s", oldWhenAsked, d.texts(), len(d.pending()), prompt)
		}
		// Its own run goes on as before.
		file := got.OwnerApproved[1]
		if _, err := d.h.doAction(t.Context(), larkxID, file.Action, map[string]any{confirmArg: file.ID}, false,
			&extCallerScope{Tier: callerTierOwner, OwnerRequest: got.ID, OwnerThread: got.Thread, OwnerTopic: got.askTopic(), OwnerTurn: true}, nil); err != nil {
			t.Fatal(err)
		}
		if last := d.calls[len(d.calls)-1]; last.Name != "send_files" || len(last.Args) != 2 {
			t.Errorf("the assistant's run sent %+v", last)
		}
	}
}

// A refused call is over once the owner heard so, whatever happens next.
func TestOwnerConfirmRefusedCallDoesNotRunLater(t *testing.T) {
	d := newDirectConfirm(t)
	d.fail["一"] = extproto.Errorf(extproto.ErrCannotSend, "对方已离职")
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	d.arrives("/ai 确认")
	d.waitReply()
	if left := d.pending(); len(left) != 0 {
		t.Fatalf("still approved after it failed: %+v", left)
	}
}

// Another version of the hub may have filed calls this one leaves to the
// assistant. They do not run, and nobody runs them later either.
func TestOwnerConfirmChecksTheListAgainAfterARestart(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"),
		directCall{"edit_message", map[string]any{"chat": "elsewhere", "message_id": "m1", "text": "改后"}},
		directCall{"send_files", map[string]any{"chat": "elsewhere", "paths": "/tmp/a.pdf"}},
		sendElsewhere("二"))
	approved := d.says(true, "/ai 确认")
	d.sp.mu.Lock()
	approved.Status, approved.OwnerDirect = triggerStatusHeld, true
	approved.OwnerApproved[2].Digests = ""
	err := d.sp.persistTriggerOnlyLocked(approved)
	d.sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	d.restarts()
	reply := d.waitReply()
	if got := strings.Join(d.texts(), ""); got != "一二" {
		t.Fatalf("ran %q", got)
	}
	if lines := strings.Split(reply, "\n"); !strings.Contains(lines[2], "已成功") || !strings.Contains(lines[3], "没有执行") ||
		!strings.Contains(lines[4], "没有执行") || !strings.Contains(lines[5], "已成功") {
		t.Errorf("told %q", reply)
	}
	if left := d.pending(); len(left) != 0 {
		t.Errorf("still approved: %+v", left)
	}
	d.waitStatus(approved.Ref, "delivered")
}
