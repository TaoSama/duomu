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
	d.h.runOwnerConfirms(approved.ID)
	if got := d.request(approved.Ref); got.Status != triggerStatusHeld || len(got.OwnerApproved) != 1 || len(d.texts()) != 0 {
		t.Fatalf("ran while signed out: %+v", got)
	}
	r.mu.Lock()
	r.status.State = extproto.StateOK
	r.mu.Unlock()
	d.h.runOwnerConfirms(approved.ID)
	if len(d.texts()) != 1 {
		t.Fatalf("ran %v once signed in", d.texts())
	}
}

func TestOwnerConfirmCalledOffBeforeItRuns(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给另一个群", sendElsewhere("一"))
	approved := d.approves()
	d.says(true, "/ai 先别发")
	d.h.runOwnerConfirms(approved.ID)
	if reply := d.waitReply(); !strings.Contains(reply, "没有执行") || len(d.texts()) != 0 {
		t.Fatalf("told %q, ran %v", reply, d.texts())
	}
}

func TestOwnerConfirmSendsTheFilesTheOwnerSaw(t *testing.T) {
	files := directCall{"send_files", map[string]any{"chat": "elsewhere", "paths": "/tmp/a.pdf"}}
	for _, changed := range []bool{false, true} {
		d := newDirectConfirm(t)
		d.asks("/ai 把文件发给另一个群", files)
		if changed {
			d.digest = "d2"
		}
		d.arrives("/ai 确认")
		reply := d.waitReply()
		if changed != strings.Contains(reply, "文件内容在确认之后变了") || changed != (len(d.texts()) == 0) {
			t.Errorf("changed=%v: told %q, ran %v", changed, reply, d.texts())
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
