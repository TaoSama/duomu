package duomu

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// changes delivers what became of an earlier message of the owner's.
func (d *directConfirm) changes(message, text string, view *extproto.MessageView) {
	d.t.Helper()
	if err := d.h.incoming(d.h.cat[larkxID], incomingMsg{Chat: "group", ChatKind: chatGroup, ID: message, Mine: true,
		Topic: "root_1", Text: text, View: view, At: time.Now(), Live: true, Updated: true}); err != nil {
		d.t.Fatal(err)
	}
}

func (d *directConfirm) recalls(message string) {
	d.t.Helper()
	d.changes(message, "", &extproto.MessageView{Kind: "recalled"})
}

func (d *directConfirm) wantNotRun(reply string) {
	d.t.Helper()
	if !strings.Contains(reply, "没有执行。原因："+confirmWithdrawn) || len(d.texts()) != 0 || len(d.pending()) != 0 {
		d.t.Errorf("told %q, ran %v, still approved %v", reply, d.texts(), d.pending())
	}
}

func TestOwnerConfirmWithdrawnBeforeItRuns(t *testing.T) {
	for name, withdraw := range map[string]func(d *directConfirm, message string){
		"recalled":  func(d *directConfirm, m string) { d.recalls(m) },
		"canceled":  func(d *directConfirm, m string) { d.changes(m, "/ai 取消", nil) },
		"added to":  func(d *directConfirm, m string) { d.changes(m, "/ai 确认，另外改成明天", nil) },
		"forgotten": func(d *directConfirm, m string) { d.changes(m, "", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			d := newDirectConfirm(t)
			d.asks("/ai 发给elsewhere群，然后把回复告诉我", sendElsewhere("一"))
			approved := d.approves()
			d.changes(approved.Ref, "/ai 确认", nil) // changes nothing the owner said
			if len(d.pending()) != 1 {
				t.Fatal("an update that says the same dropped it")
			}
			withdraw(d, approved.Ref)
			if len(d.pending()) != 0 {
				t.Fatal("still approved once the change was filed")
			}
			d.h.runOwnerConfirms(approved.Thread, approved.ID)
			d.wantNotRun(d.waitReply())
			d.waitStatus(approved.Ref, "delivered") // the rest of the task went with it
			if at := d.replies[0].ReplyTo; name == "recalled" && at != "root_1" {
				t.Errorf("answered %q, which is gone", at)
			}
		})
	}
}

// What went out before the recall is told as sent; the rest stays.
func TestOwnerConfirmRecalledHalfway(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"), sendElsewhere("二"), sendElsewhere("三"))
	approved := d.approves()
	recalled := make(chan struct{})
	d.duringSend = func() {
		d.duringSend = nil
		d.recalls(approved.Ref)
		close(recalled)
	}
	d.h.runOwnerConfirms(approved.Thread, approved.ID)
	<-recalled
	lines := strings.Split(d.waitReply(), "\n")
	if got := strings.Join(d.texts(), ""); got != "一" || !strings.Contains(lines[2], "已成功") ||
		!strings.Contains(lines[3], "没有执行") || !strings.Contains(lines[4], "没有执行") {
		t.Fatalf("ran %q, told %q", got, lines)
	}
}

// Whichever comes first, what the owner is told is what happened.
func TestOwnerConfirmRecallRacesTheClaim(t *testing.T) {
	d := newDirectConfirm(t)
	for range 8 {
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		approved := d.approves()
		var wg sync.WaitGroup
		wg.Go(func() { d.recalls(approved.Ref) })
		wg.Go(func() { d.h.runOwnerConfirms(approved.Thread, approved.ID) })
		wg.Wait()
		if reply := d.waitReply(); strings.Contains(reply, "已成功") != (len(d.texts()) == 1) ||
			strings.Contains(reply, "没有执行") != (len(d.texts()) == 0) || len(d.pending()) != 0 {
			t.Fatalf("told %q, ran %v", reply, d.texts())
		}
	}
}

func TestOwnerConfirmRecallHeardAfterARestart(t *testing.T) {
	t.Run("news first", func(t *testing.T) {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		approved := d.approves()
		st, err := loadState(d.sp.db)
		if err != nil {
			t.Fatal(err)
		}
		d.sp.mu.Lock()
		d.sp.st = st
		d.sp.mu.Unlock()
		d.recalls(approved.Ref)
		d.h.resumeOwnerConfirms()
		d.wantNotRun(d.waitReply())
	})
	t.Run("news still to come", func(t *testing.T) {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		d.approves()
		d.reads = func() error { return extproto.Errorf(extproto.ErrMessageRecalled, "该消息已撤回或移除") }
		d.restarts()
		d.wantNotRun(d.waitReply())
	})
	t.Run("cannot tell", func(t *testing.T) {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		approved := d.approves()
		d.reads = func() error { return errors.New("timeout") }
		d.h.runOwnerConfirms(approved.Thread, "")
		if got := d.request(approved.Ref); got.Status != triggerStatusHeld || len(d.texts()) != 0 {
			t.Fatalf("ran without knowing: %+v, sent %v", got, d.texts())
		}
		d.reads = nil
		d.h.runOwnerConfirms(approved.Thread, "")
		if len(d.texts()) != 1 {
			t.Fatalf("ran %v once it could tell", d.texts())
		}
	})
}

// The assistant's own run of an approved call is held to the same.
func TestOwnerConfirmWithdrawnBeforeTheAssistantRunsIt(t *testing.T) {
	d := newDirectConfirm(t)
	edit := directCall{"edit_message", map[string]any{"chat": "elsewhere", "message_id": "m1", "text": "改后"}}
	d.asks("/ai 改一下那条", edit)
	got := d.request(d.arrives("/ai 确认"))
	d.recalls(got.Ref)
	_, err := d.h.doAction(t.Context(), larkxID, edit.action, map[string]any{confirmArg: got.OwnerApproved[0].ID}, false,
		&extCallerScope{Tier: callerTierOwner, OwnerRequest: got.ID, OwnerThread: got.Thread, OwnerTopic: got.askTopic(), OwnerTurn: true}, nil)
	if err == nil || len(d.calls) != 0 {
		t.Fatalf("ran %+v, err %v", d.calls, err)
	}
}

// A recall seen while reading history is not filed yet when the call is taken.
func TestOwnerConfirmChecksTheMessageWhenTaken(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	approved := d.approves()
	d.h.store.updateMsgView(convID(larkxID, "group"), approved.Ref, "/ai 取消", nil)
	d.h.runOwnerConfirms(approved.Thread, approved.ID)
	d.wantNotRun(d.waitReply())
}
