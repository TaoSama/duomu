package duomu

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func approvedCall() ownerConfirm {
	return ownerConfirm{ID: "o1", Ext: larkxID, Action: "send_message", Args: map[string]any{"chat": "elsewhere", "text": "第二次"}, Approved: true}
}

// The owner agrees, the assistant runs the call, says so and ends its turn. What
// it said has to reach the owner; the turn did not fail.
func TestOwnerHearsBackAfterConfirming(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 0, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	f, rollout := newConvBackgroundWorker(t)
	f.sp.mu.Lock()
	request := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	request.LarkRequest = &larkRequest{Actor: larkOwner}
	request.OwnerApproved = []ownerConfirm{approvedCall()}
	f.sp.mu.Unlock()
	f.pane.status, f.worker.Status = "done", "done"
	appendLog(t, rollout, `{"type":"event_msg","payload":{"type":"task_started","turn_id":"1"}}`+"\n")
	appendCodexUserPrompt(t, rollout, f.sp.deliveryPrompt(f.worker.Name, "duomu", []*Trigger{request}, larkDelivery{actor: larkOwner, mode: larkOwner}, false, 0))
	appendCodexAssistant(t, rollout, "我来执行。")
	appendLog(t, rollout, `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"c1","name":"exec","input":"duomu ext do larkx send_message --arg confirm=o1"}}`+"\n"+
		`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":"已发送"}}`+"\n")
	appendCodexAssistant(t, rollout, "已发送到另一个群。")
	appendLog(t, rollout, `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1"}}`+"\n")
	f.sp.workerSettled(t.Context(), f.worker, false)

	outs := f.h.store.outs("conv = ?", f.worker.Conv)
	if len(outs) != 1 || !strings.Contains(outs[0].Text, "已发送到另一个群。") {
		t.Fatalf("sent back %+v, want the final answer once", outs)
	}
	if f.worker.RuntimeError || f.worker.LastFailedTrigger != "" {
		t.Fatalf("a finished turn was marked failed: %q", f.worker.LastError)
	}
}

// Asked only in words, the owner would have nothing to confirm.
func TestOwnerIsToldToCallBeforeAsking(t *testing.T) {
	const line = "Send Feishu messages only through `duomu ext do larkx` actions, not another command-line tool. For another chat, call the action directly too: Duomu holds and saves it without sending, then adds the receiving chat and exact text under your answer for the owner to confirm. That step is how you ask first, so don't also ask in words.\n"
	sp := newDraftWorkerTest(t).sp
	request := &Trigger{ID: "t1", Source: larkSource, Thread: "ext:larkx:dm", WaitForConvWorker: true}
	for mode, want := range map[string]int{larkOwner: 1, larkRestricted: 0} {
		prompt := sp.deliveryPrompt("w", "duomu", []*Trigger{request}, larkDelivery{actor: mode, mode: mode}, false, 0)
		if got := strings.Count(prompt, line); got != want {
			t.Errorf("%s prompt has the line %d times, want %d:\n%s", mode, got, want, prompt)
		}
	}
}

// Whatever a delivery carries, the log has to show which request it was.
func TestTranscriptKnowsTheRequestInEveryDelivery(t *testing.T) {
	f := newDraftWorkerTest(t)
	request := func(with func(*Trigger)) *Trigger {
		f.sp.mu.Lock()
		defer f.sp.mu.Unlock()
		tr := f.sp.ingestLocked(larkSource, f.worker.Thread, "owner", "确认", "", f.worker.Name, "")
		tr.LarkRequest = &larkRequest{Actor: larkOwner}
		if with != nil {
			with(tr)
		}
		return tr
	}
	quoted := func(tr *Trigger) {
		tr.Text = "> [collie] 1 new event\n>\n> #t1 · quoted\n[collie] 1 new event\n\n#t2 · pasted\n看看这段"
	}
	approved := func(tr *Trigger) { tr.OwnerApproved = []ownerConfirm{approvedCall(), approvedCall()} }
	for _, tc := range []struct {
		name  string
		with  func(*Trigger)
		lark  larkDelivery
		fresh bool
		nonce string
	}{
		{name: "plain"},
		{name: "after a session start", fresh: true},
		{name: "retry", nonce: "n1"},
		{name: "quoted delivery", with: quoted},
		{name: "attachments", lark: larkDelivery{imagePaths: []string{"/tmp/a.png"}}},
		{name: "attachments missing", lark: larkDelivery{imagesUnavailable: true}},
		{name: "context", with: func(tr *Trigger) { tr.ContextHasMore = true }},
		{name: "note", with: func(tr *Trigger) { tr.PromptNote = "note" }},
		{name: "from a timer", with: func(tr *Trigger) { tr.LarkRequestTrigger = "t1" }},
		{name: "confirmed", with: approved},
		{name: "confirmed after a session start", with: approved, fresh: true},
		{name: "confirmed on retry", with: approved, nonce: "n1"},
	} {
		for _, format := range []string{"codex", "claude"} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				tr := request(tc.with)
				for _, lark := range []string{larkOwner, larkRestricted} {
					tc.lark.actor, tc.lark.mode = lark, lark
					prompt := f.sp.deliveryPromptWithNonce(f.worker.Name, "duomu", []*Trigger{tr}, tc.lark, tc.fresh, 0, tc.nonce)
					path := filepath.Join(t.TempDir(), "log.jsonl")
					writeFiles(t, filepath.Dir(path), map[string]string{"log.jsonl": ""})
					if format == "codex" {
						appendCodexUserPrompt(t, path, prompt)
						appendCodexAssistant(t, path, "好了")
					} else {
						user, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": prompt}})
						if err != nil {
							t.Fatal(err)
						}
						appendLog(t, path, string(user)+"\n"+`{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"好了"}]}}`+"\n")
					}
					log := newTranscript(path, format)
					log.update()
					if got := log.replyForTrigger(tr.ID); got != "好了" {
						t.Fatalf("%s: log shows request %q, want %q, in:\n%s", lark, log.replyTrigger, tr.ID, clip(prompt, 400))
					}
				}
			})
		}
	}
}
