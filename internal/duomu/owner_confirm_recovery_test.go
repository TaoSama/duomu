package duomu

import (
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

// approves files the owner's yes without running it, as if the hub stopped there.
func (d *directConfirm) approves() *Trigger {
	d.t.Helper()
	approved := d.says(true, "/ai 确认")
	if !approved.OwnerDirect || approved.Status != triggerStatusHeld {
		d.t.Fatalf("the hub did not take it: %+v", approved)
	}
	return approved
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
	d.asks("/ai 发给另一个群", sendElsewhere("一"), sendElsewhere("二"), sendElsewhere("三"))
	approved := d.approves()
	// The hub stopped with the first call taken and received, the second taken and nothing known.
	scope := &extCallerScope{OwnerThread: approved.Thread, OwnerTurn: true}
	for _, c := range approved.OwnerApproved[:2] {
		if _, _, err := d.h.takeOwnerConfirm(c.Ext, c.Action, c.ID, scope); err != nil {
			t.Fatal(err)
		}
	}
	d.sent[approved.OwnerApproved[0].ID] = true
	d.restarts()
	reply := d.waitReply()
	if got := d.texts(); len(got) != 1 || got[0] != "三" {
		t.Fatalf("ran %v, want only the call nobody had taken", got)
	}
	if lines := strings.Split(reply, "\n"); !strings.Contains(lines[2], "已成功") || !strings.Contains(lines[3], "结果不明") || !strings.Contains(lines[4], "已成功") {
		t.Errorf("told %q", reply)
	}
	if !d.ours("m") {
		t.Error("the message its receipt named was not known by its id")
	}
	d.waitStatus(approved.Ref, "delivered")
	d.restarts()
	if len(d.texts()) != 1 || len(d.replies) != 1 {
		t.Errorf("a second restart ran it again: %v, told %d times", d.texts(), len(d.replies))
	}
}

// The other hub may have run it before this one took over.
func TestOwnerConfirmNeverRunsAfterAFailover(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给另一个群", sendElsewhere("一"))
	approved := d.approves()
	d.sp.mu.Lock()
	approved.OwnerEpoch++
	d.sp.mu.Unlock()
	d.h.resumeOwnerConfirms()
	if reply := d.waitReply(); !strings.Contains(reply, "结果不明") || len(d.texts()) != 0 || len(d.pending()) != 0 {
		t.Fatalf("told %q, ran %v, left %v", reply, d.texts(), d.pending())
	}
}

func TestOwnerConfirmWaitsForFeishu(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给另一个群", sendElsewhere("一"))
	approved := d.approves()
	r := d.h.run(larkxID)
	r.mu.Lock()
	r.status.State = extproto.StateNotSignedIn
	r.mu.Unlock()
	d.h.runOwnerConfirms(approved.ID, false)
	if got := d.request(approved.Ref); got.Status != triggerStatusHeld || len(got.OwnerApproved) != 1 || len(d.texts()) != 0 {
		t.Fatalf("ran while signed out: %+v", got)
	}
	r.mu.Lock()
	r.status.State = extproto.StateOK
	r.mu.Unlock()
	d.h.runOwnerConfirms(approved.ID, false)
	if len(d.texts()) != 1 {
		t.Fatalf("ran %v once signed in", d.texts())
	}
}

func TestOwnerConfirmCalledOffBeforeItRuns(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给另一个群", sendElsewhere("一"))
	approved := d.approves()
	d.says(true, "/ai 先别发")
	d.h.runOwnerConfirms(approved.ID, false)
	if reply := d.waitReply(); !strings.Contains(reply, "没有执行") || len(d.texts()) != 0 {
		t.Fatalf("told %q, ran %v", reply, d.texts())
	}
}

func TestOwnerConfirmSendsTheFilesTheOwnerSaw(t *testing.T) {
	for _, action := range []string{"send_images", "send_files"} {
		for _, changed := range []bool{false, true} {
			d := newDirectConfirm(t)
			d.asks("/ai 把文件发给另一个群", directCall{action, map[string]any{"chat": "elsewhere", "paths": "/tmp/a.png"}})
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
			if len(d.calls) != 1 || d.calls[0].Name != checkedSendActions[action] || d.calls[0].Args["digests"] != "d1" {
				t.Errorf("%s: ran %+v", action, d.calls)
			}
		}
	}
}

// A connector that cannot check files, when asked or by the time it is
// approved, gets nothing from the hub: the assistant runs what is left.
func TestOwnerConfirmLeavesUncheckedFilesToTheAssistant(t *testing.T) {
	for _, oldWhenAsked := range []bool{true, false} {
		d := newDirectConfirm(t)
		d.old = oldWhenAsked
		d.asks("/ai 发给另一个群", sendElsewhere("你好"), directCall{"send_files", map[string]any{"chat": "elsewhere", "paths": "/tmp/a.pdf"}})
		d.old = true
		got := d.waitStatus(d.arrives("/ai 确认"), "queued")
		prompt := d.sp.deliveryPrompt("w", "duomu", []*Trigger{&got}, larkDelivery{}, false, 1)
		left, ran := 2, 0
		if !oldWhenAsked { // the text went out before the files were turned down
			left, ran = 1, 1
			if reply := d.waitReply(); !strings.Contains(reply, "已成功") || !strings.Contains(prompt, reply) {
				t.Errorf("told %q, the assistant got\n%s", reply, prompt)
			}
		}
		if strings.Count(prompt, confirmArg+"=") != left || len(d.texts()) != ran || len(d.pending()) != left {
			t.Fatalf("old when asked %v: ran %v, still approved %d:\n%s", oldWhenAsked, d.texts(), len(d.pending()), prompt)
		}
		// Its own run goes on as before.
		file := got.OwnerApproved[left-1]
		if _, err := d.h.doAction(t.Context(), larkxID, file.Action, map[string]any{confirmArg: file.ID}, false,
			&extCallerScope{Tier: callerTierOwner, OwnerRequest: got.ID, OwnerThread: got.Thread, OwnerTurn: true}, nil); err != nil {
			t.Fatal(err)
		}
		if last := d.calls[len(d.calls)-1]; last.Name != "send_files" || last.Args["digests"] != nil {
			t.Errorf("the assistant's run sent %+v", last)
		}
	}
}

// A refused call is over once the owner heard so, whatever happens next.
func TestOwnerConfirmRefusedCallDoesNotRunLater(t *testing.T) {
	d := newDirectConfirm(t)
	d.fail["一"] = extproto.Errorf(extproto.ErrCannotSend, "对方已离职")
	d.asks("/ai 发给另一个群", sendElsewhere("一"))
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
	d.asks("/ai 发给另一个群", sendElsewhere("一"),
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
