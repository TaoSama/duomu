package duomu

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// notes are what the main chat was told, newest last.
func (f *ownerConfirmFixture) notes() (out []*Entry) {
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	for _, e := range f.sp.st.Entries {
		if e.Tone == toneOwnerCall {
			c := *e
			out = append(out, &c)
		}
	}
	return out
}

func TestOwnerSendsElsewhereAtOnce(t *testing.T) {
	d := newDirectConfirm(t)
	asked := d.says(true, "/ai 跟elsewhere群说明天 10 点上线")
	call := sendElsewhere("明天 10 点上线")
	if rec := d.do(assistantFor(asked), call.action, call.args); rec.Code != http.StatusOK || len(d.calls) != 1 || len(d.pending()) != 0 {
		t.Fatalf("send = %d %s, %d calls, %d pending", rec.Code, rec.Body, len(d.calls), len(d.pending()))
	}
	// The same call again, whoever makes it, does not go out twice.
	for _, w := range []Worker{assistantFor(asked), {Thread: mainThread, LarkRequestTrigger: asked.ID}} {
		if rec := d.do(w, call.action, call.args); rec.Code == http.StatusOK || len(d.calls) != 1 {
			t.Fatalf("sent twice: %d %s", rec.Code, rec.Body)
		}
	}
	notes := d.notes()
	if len(notes) != 1 || !notes[0].Check || notes[0].Role != "collie" || notes[0].Thread != mainThread ||
		!strings.HasPrefix(notes[0].Text, "已按你的 `/ai` 发到「elsewhere群」：“明天 10 点上线”。\n\n[查看原请求](#/inbox/larkx/group") {
		t.Fatalf("main chat got %q", notes[0].Text)
	}

	// More of the same request joins that message until the owner has read it.
	d.do(assistantFor(asked), "send_message", sendElsewhere("第二条").args)
	if notes = d.notes(); len(notes) != 1 || !strings.Contains(notes[0].Text, "第二条") {
		t.Fatalf("second send: %+v", notes)
	}
	d.sp.mu.Lock()
	err := d.sp.dismissLocked(notes[0].ID)
	d.sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	d.do(assistantFor(asked), "send_message", sendElsewhere("第三条").args)
	if notes = d.notes(); len(notes) != 2 || strings.Contains(notes[1].Text, "第二条") {
		t.Fatalf("after it was read: %+v", notes)
	}

	// A new request may say the same thing again.
	if rec := d.do(assistantFor(d.says(true, "/ai tell elsewhere again")), call.action, call.args); rec.Code != http.StatusOK {
		t.Fatalf("new request = %d %s", rec.Code, rec.Body)
	}
	if notes = d.notes(); !strings.HasPrefix(notes[2].Text, "As you asked with `/ai`, sent to “elsewhere群”: “明天 10 点上线”.\n\n[View request](") {
		t.Fatalf("English request: %q", notes[2].Text)
	}
}

func TestOwnerSendThatFailsIsToldAndNotRepeated(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		zh, en string
	}{
		"refused": {extproto.Errorf(extproto.ErrCannotSend, "no"), "没有发到「elsewhere群」：“你好”。原因：飞书拒收。", "Not sent to “elsewhere群”: “你好”. Reason: cannot send."},
		"unclear": {extproto.Errorf(extproto.ErrTimeout, "slow"), "不确定有没有发到「elsewhere群」：“你好”。没收到飞书的答复，不会重发，请到飞书看一眼。",
			"Unclear whether this was sent to “elsewhere群”: “你好”. Feishu didn't confirm. It won't be sent again, so please check in Feishu."},
	} {
		for request, want := range map[string]string{"/ai 跟elsewhere群说你好": tc.zh, "/ai say hi there": tc.en} {
			d := newDirectConfirm(t)
			d.fail["你好"] = tc.err
			asked := d.says(true, request)
			for range 2 {
				if rec := d.do(assistantFor(asked), "send_message", sendElsewhere("你好").args); rec.Code == http.StatusOK {
					t.Fatalf("%s: reported as sent", name)
				}
			}
			if notes := d.notes(); len(d.calls) != 1 || len(notes) != 1 || !notes[0].Check || !strings.HasPrefix(notes[0].Text, want+"\n") {
				t.Errorf("%s: %d calls, main chat got %+v, want %q", name, len(d.calls), notes[0], want)
			}
		}
	}
}

func TestOwnerActionsStillAskedFirst(t *testing.T) {
	d := newDirectConfirm(t)
	w := assistantFor(d.says(true, "/ai 处理一下"))
	// The assistant is not sure, or was told to show it first.
	if rec := d.asksFirst(w, "send_message", sendElsewhere("你好").args); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "等本人确认") {
		t.Errorf("confirm=ask = %d %s", rec.Code, rec.Body)
	}
	for action, args := range map[string]map[string]any{
		"recall_message":  {"chat": "group", "message_id": "root_1"},
		"edit_message":    {"chat": "group", "message_id": "root_1", "text": "改"},
		"urgent_message":  {"chat": "group", "message_id": "root_1", "users": "1", "type": "sms", "confirm_disturb": "true"},
		larkActionSetTone: {"tone": "新口吻"},
	} {
		if rec := d.do(w, action, args); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "等本人确认") {
			t.Errorf("%s = %d %s", action, rec.Code, rec.Body)
		}
	}
	if len(d.calls) != 0 || len(d.notes()) != 0 {
		t.Errorf("ran %+v, told %+v", d.calls, d.notes())
	}
}

// The message links to the conversation once, however many calls it covers.
func TestOwnerCallNoteLinksTheRequest(t *testing.T) {
	d := newDirectConfirm(t)
	asked := d.says(true, "/ai 发两条")
	d.sp.mu.Lock()
	asked.Thread = "ext:larkx:7000000000000000001#7000000000000000002"
	d.sp.mu.Unlock()
	for _, text := range []string{"一", "二"} {
		d.h.tellOwnerCall(ownerConfirm{Ext: larkxID, Action: "send_message", Args: sendElsewhere(text).args, Request: asked.ID}, nil)
	}
	const want = "已按你的 `/ai` 发到「elsewhere群」：“一”。\n\n已按你的 `/ai` 发到「elsewhere群」：“二”。\n\n[查看原请求](#/inbox/larkx/7000000000000000001/7000000000000000002)"
	if notes := d.notes(); len(notes) != 1 || notes[0].Text != want {
		t.Errorf("got %q, want %q", notes[0].Text, want)
	}
}

// Answering where the request came from is no news for the main chat, and a
// member's request reaches nobody else.
func TestOwnerCallNotesOnlyCoverSendsElsewhere(t *testing.T) {
	d := newDirectConfirm(t)
	owner, member := assistantFor(d.says(true, "/ai 看一下")), assistantFor(d.says(false, "/ai 发一下"))
	here := map[string]any{"chat": "group", "reply_to": "root_1", "text": "收到"}
	if rec := d.do(owner, "send_message", here); rec.Code != http.StatusOK || len(d.notes()) != 0 {
		t.Errorf("answer here = %d %s, told %+v", rec.Code, rec.Body, d.notes())
	}
	for _, args := range []map[string]any{sendElsewhere("你好").args, {"chat": "elsewhere", "text": "你好", confirmArg: confirmAsk}} {
		if rec := d.do(member, "send_message", args); rec.Code == http.StatusOK || len(d.calls) != 1 || len(d.pending()) != 0 {
			t.Errorf("member %v = %d %s", args, rec.Code, rec.Body)
		}
	}
	// The assistant tells the main chat of a merge with duomu reply --check.
	owner.Name = "replier"
	_, token := d.add(owner)
	code, body := d.post(token, "/api/super/reply", map[string]any{"thread": mainThread, "text": "已合并", "check": true})
	d.sp.mu.Lock()
	defer d.sp.mu.Unlock()
	if code != http.StatusOK || !slices.ContainsFunc(d.sp.st.Entries, func(e *Entry) bool { return e.Thread == mainThread && e.Text == "已合并" && e.Check }) {
		t.Errorf("reply --check = %d %s", code, body)
	}
}

// Once a call is up for the owner to approve, sending it at once would send it
// again when they do.
func TestOwnerCallAlreadyShownWaitsForTheOwner(t *testing.T) {
	d := newDirectConfirm(t)
	asked := d.says(true, "/ai 发给elsewhere群")
	call := sendElsewhere("你好")
	d.asksFirst(assistantFor(asked), call.action, call.args)
	for _, when := range []string{"before", "after"} {
		if rec := d.do(assistantFor(asked), call.action, call.args); rec.Code != http.StatusForbidden || len(d.calls) != 0 || len(d.pending()) != 1 {
			t.Fatalf("%s the answer: %d %s, %d calls, %d pending", when, rec.Code, rec.Body, len(d.calls), len(d.pending()))
		}
		if when == "before" {
			d.answer(asked)
		}
	}
	// What was not put to the owner still goes out.
	if rec := d.do(assistantFor(asked), call.action, sendElsewhere("另一条").args); rec.Code != http.StatusOK {
		t.Fatalf("another message = %d %s", rec.Code, rec.Body)
	}
	d.arrives("/ai 确认")
	waitFor(t, "the approved call", func() bool { return len(d.texts()) == 2 })
	if got := d.texts(); !slices.Equal(got, []string{"另一条", "你好"}) {
		t.Errorf("sent %q", got)
	}
}

// The hub stops between taking a call and hearing back.
func TestOwnerCallCutShortByARestart(t *testing.T) {
	d := newDirectConfirm(t)
	asked := d.says(true, "/ai 跟elsewhere群说你好")
	call := sendElsewhere("你好")
	if err := d.h.claimOwnerCall(ownerConfirm{ID: "r1", Ext: larkxID, Action: call.action, Args: call.args, Request: asked.ID}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		d.restarts()
		d.h.tellInterruptedOwnerCalls()
		if notes := d.notes(); len(notes) != 1 || !notes[0].Check || strings.Count(notes[0].Text, "不确定有没有发到「elsewhere群」：“你好”") != 1 {
			t.Fatalf("main chat got %+v", notes)
		}
		if rec := d.do(assistantFor(asked), call.action, call.args); rec.Code == http.StatusOK || len(d.calls) != 0 {
			t.Fatalf("sent after a restart: %d %s", rec.Code, rec.Body)
		}
	}
	// One that ended is not told again.
	d.do(assistantFor(asked), call.action, sendElsewhere("第二条").args)
	d.restarts()
	d.h.tellInterruptedOwnerCalls()
	if notes := d.notes(); len(notes) != 1 || strings.Count(notes[0].Text, "第二条") != 1 {
		t.Errorf("main chat got %+v", notes)
	}
}

func TestOwnerCallNoteSaysWhatWentOut(t *testing.T) {
	d := newDirectConfirm(t)
	d.h.store.addMsg(InboxMsg{ID: "root_1", Conv: convID(larkxID, "group"), At: time.Now(), Text: strings.Repeat("长", ownerCallExcerptRunes+1)})
	excerpt := strings.Repeat("长", ownerCallExcerptRunes) + " …"
	for _, tc := range []struct {
		action string
		args   map[string]any
		zh, en string
	}{
		{"forward_message", map[string]any{"chat": "group", "message_id": "root_1", "target": "elsewhere"},
			"转发到「elsewhere群」：引用的消息：“" + excerpt + "”。", "forwarded to “elsewhere群”: the message you referred to: “" + excerpt + "”."},
		{"forward_message", map[string]any{"chat": "group", "message_id": "gone", "target": "elsewhere"},
			"转发到「elsewhere群」：引用的消息。", "forwarded to “elsewhere群”: the message you referred to."},
		{"forward_topic", map[string]any{"chat": "group", "thread_id": "th", "message_id": "root_1", "target": "elsewhere"},
			"转发到「elsewhere群」：话题：“" + excerpt + "”。", "forwarded to “elsewhere群”: a topic: “" + excerpt + "”."},
		{"send_files", map[string]any{"chat": "elsewhere", "paths": "/tmp/dir/a.pdf\n/tmp/b, c.zip\n", "text": "看附件"},
			"发到「elsewhere群」：a.pdf、b, c.zip：“看附件”。", "sent to “elsewhere群”: a.pdf, b, c.zip: “看附件”."},
		{"send_images", map[string]any{"chat": "elsewhere", "paths": "/tmp/a.png"},
			"发到「elsewhere群」：a.png。", "sent to “elsewhere群”: a.png."},
		{"urgent_message", map[string]any{"chat": "elsewhere", "message_id": "x"},
			"发应用内加急到「elsewhere群」。", "sent as an in-app alert to “elsewhere群”."},
	} {
		for request, want := range map[string]string{"/ai 去做": "已按你的 `/ai` " + tc.zh, "/ai do it": "As you asked with `/ai`, " + tc.en} {
			asked := d.says(true, request)
			d.h.tellOwnerCall(ownerConfirm{Ext: larkxID, Action: tc.action, Args: tc.args, Request: asked.ID}, nil)
			notes := d.notes()
			if got, _, _ := strings.Cut(notes[len(notes)-1].Text, "\n"); got != want {
				t.Errorf("%s: got %q, want %q", tc.action, got, want)
			}
		}
	}
}
