package duomu

import (
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestOwnerConfirmCancelUncertainAnswer(t *testing.T) {
	d := newDirectConfirm(t)
	d.twoAnswers()
	d.fail["第一件"] = extproto.Errorf(extproto.ErrUncertain, "unknown")
	d.replyToAnswer("sent_1", "/ai 确认")
	d.h.resumeOwnerConfirms()
	d.waitReply()
	stopped := d.replyToAnswer("sent_1", "/ai 取消")
	if !strings.Contains(stopped.PromptNote, "可能已经执行，请先到飞书核对") || strings.Contains(stopped.PromptNote, "撤不回") || len(d.pending()) != 1 {
		t.Fatalf("note %q, pending %d", stopped.PromptNote, len(d.pending()))
	}
}

func TestOwnerConfirmCancelClaimedByQuotingApproval(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	approved := d.approves()
	d.beforeRun = func() {
		d.replyToAnswer(approved.Ref, "/ai 先别发")
		d.refuses = extproto.Errorf(errNotConnected, "offline")
	}
	d.h.runOwnerConfirms(approved.Thread, approved.ID)
	d.refuses = nil
	d.h.run(larkxID).refreshStatus(t.Context())
	if reply := d.waitReply(); !strings.Contains(reply, ownerConfirmCanceledText) || len(d.texts()) != 0 {
		t.Fatalf("reply %q, ran %v", reply, d.texts())
	}
}

func TestOwnerConfirmCancelLabels(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", directCall{"send_images", map[string]any{"chat": "elsewhere", "paths": "/tmp/a.png\n/tmp/b.png"}}, sendElsewhere("示例开头"))
	note := d.replyToAnswer("other", "/ai 取消").PromptNote
	for _, want := range []string{"给“elsewhere群”发图片 2 张", "给“elsewhere群”发消息“示例开头”", "请重新提一次"} {
		if !strings.Contains(note, want) {
			t.Errorf("missing %q in %q", want, note)
		}
	}
}

func TestOwnerConfirmCancelLegacyMissingIDs(t *testing.T) {
	now := time.Now()
	a := ConvAsk{
		Confirms:      []ownerConfirm{{ID: "old", Approved: true, At: now}, {ID: "known", Answer: "answer", At: now}},
		ConfirmStates: []ownerConfirmState{{ID: "running", State: ownerConfirmStateClaimed}, {ID: "other", State: ownerConfirmStateClaimed, AnswerMessage: "other"}},
	}
	a.settleOwnerConfirms(false, true, "unrelated", "", "取消", now, map[string]ownerReceipt{"answer": {message: "known", seen: true}}, &extStore{}, nil)
	if len(a.Confirms) != 1 || a.Confirms[0].ID != "known" || a.ConfirmStates[0].StopAt.IsZero() || !a.ConfirmStates[1].StopAt.IsZero() {
		t.Fatal("cancellation crossed answer IDs")
	}
}
