package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/TaoSama/duomu/internal/extproto"
)

type ownerConfirmFixture struct {
	t    *testing.T
	sp   *Super
	h    *extHost
	mux  *http.ServeMux
	sent []extproto.ActionsDo

	terminal *fakeHerdr
	settled int // answers delivered, as messages sent_1, sent_2…
}

const confirmThread = "ext:larkx:group#root_1"

func newOwnerConfirmFixture(t *testing.T) *ownerConfirmFixture {
	f := &ownerConfirmFixture{t: t}
	f.sp, f.h, f.terminal, f.mux, _ = newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MActionsDo {
			var req extproto.ActionsDo
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			f.sent = append(f.sent, req)
		}
		return extproto.ActionResult{Text: "ok"}, nil
	})
	for _, chat := range []string{"group", "elsewhere"} {
		putLarkActionConv(t, f.sp, f.h, InboxConv{ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Name: chat + "群", Kind: chatGroup, On: true, Anyone: true, LarkPublicEpoch: 1})
	}
	return f
}

// says files a message in the topic and returns the request it makes.
func (f *ownerConfirmFixture) says(owner bool, text string) *Trigger {
	f.t.Helper()
	trigger := f.receives(owner, text, nil)
	if trigger == nil {
		f.t.Fatalf("%q made no request", text)
	}
	return trigger
}

func (f *ownerConfirmFixture) receives(owner bool, text string, with func(*incomingMsg)) *Trigger {
	f.t.Helper()
	no, yes := false, true
	in := incomingMsg{Chat: "group", ChatKind: chatGroup, ID: uuid.NewString(), Mine: owner, Topic: "root_1", Text: text, At: time.Now(),
		Live: true, OtherMention: &no, HumanSender: &yes}
	if !owner {
		in.Sender, in.SenderName = "member", "同事"
	}
	if with != nil {
		with(&in)
	}
	in.SentAt = in.At
	_, trigger, err := f.h.fileIncoming(f.h.cat[larkxID], in)
	if err != nil {
		f.t.Fatalf("file %q: %v", text, err)
	}
	return trigger
}

func (f *ownerConfirmFixture) do(w Worker, action string, args map[string]any) *httptest.ResponseRecorder {
	f.t.Helper()
	w.Name, w.PaneID, w.InstanceID = "w", "w:p1", uuid.NewString()
	f.sp.mu.Lock()
	f.sp.st.Workers[w.Name] = &w
	f.sp.mu.Unlock()
	return scopedCall(f.mux, http.MethodPost, "/api/super/ext/larkx/do", issueWorkerTokenForTest(f.t, f.sp, &w), map[string]any{"action": action, "args": args})
}

// asksFirst has the owner approve the call before it runs.
func (f *ownerConfirmFixture) asksFirst(w Worker, action string, args map[string]any) *httptest.ResponseRecorder {
	args = maps.Clone(args)
	args[confirmArg] = confirmAsk
	return f.do(w, action, args)
}

func (f *ownerConfirmFixture) answer(request *Trigger) string {
	f.t.Helper()
	return f.answers(request, "准备好了", runInfo{}).Text
}

func (f *ownerConfirmFixture) answers(request *Trigger, text string, run runInfo) *OutboxItem {
	f.t.Helper()
	o, err := f.h.sendOut(confirmThread, text, extproto.KindAnswer, run, request.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	f.settle(o.Ref, extproto.DeliverySent)
	return o
}

func (f *ownerConfirmFixture) settle(ref, state string) {
	f.t.Helper()
	o := f.h.store.out(ref)
	o.State, o.DoneAt = state, time.Now()
	f.settled++
	o.MessageID = fmt.Sprintf("sent_%d", f.settled)
	if err := f.h.store.putOut(o); err != nil {
		f.t.Fatal(err)
	}
	if state == extproto.DeliverySent {
		f.h.setConfirmShown(o.Conv, ref, o.DoneAt)
	}
}

func (f *ownerConfirmFixture) pending() []ownerConfirm {
	return f.h.store.mustConv(f.t, "larkx:group").askOf("root_1").Confirms
}

func assistantFor(t *Trigger) Worker {
	return Worker{Thread: confirmThread, Conv: "larkx:group#root_1", ConvTrigger: t.ID, OwnerSession: true}
}

var confirmCommand = regexp.MustCompile(`duomu ext do larkx (\S+) --arg confirm=(\w+)`)

func TestOwnerFeishuSendsElsewhereAfterConfirming(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	asked := f.says(true, "/ai 发到另一个群，再把话题转过去")
	const text = "明天 10 点上线"
	calls := []struct {
		action string
		args   map[string]any
	}{
		{"send_message", map[string]any{"chat": "elsewhere", "text": text}},
		{"send_message", map[string]any{"chat": "group", "text": "群主聊也说一声"}},
		{"forward_topic", map[string]any{"chat": "group", "thread_id": "th_1", "target": "elsewhere"}},
		{"recall_message", map[string]any{"chat": "group", "message_id": "root_1"}},
	}
	for range 2 { // asking again in the same turn is the same question
		for _, c := range calls {
			if rec := f.asksFirst(assistantFor(asked), c.action, c.args); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "等本人确认") {
				t.Fatalf("%s %v = %d %s, want a confirmation", c.action, c.args, rec.Code, rec.Body)
			}
		}
	}
	// Answering in the topic itself needs nobody's permission.
	if rec := f.do(assistantFor(asked), "send_message", map[string]any{"chat": "group", "reply_to": "root_1", "text": "收到"}); rec.Code != http.StatusOK || len(f.sent) != 1 {
		t.Fatalf("reply in the topic = %d %s", rec.Code, rec.Body)
	}
	f.sent = nil
	shown := f.answer(asked)
	for _, want := range []string{"等你确认", "elsewhere群", text, "群主聊也说一声", "4. ", "/ai 确认"} {
		if !strings.Contains(shown, want) {
			t.Errorf("answer lacks %q:\n%s", want, shown)
		}
	}
	if strings.Contains(shown, "5. ") {
		t.Errorf("a repeated call was listed twice:\n%s", shown)
	}

	// Someone else agreeing changes nothing.
	member := f.says(false, "/ai 确认")
	if len(member.OwnerApproved) != 0 {
		t.Fatalf("a member approved: %+v", member.OwnerApproved)
	}
	pending := f.pending()
	if len(pending) != 4 || pending[0].Approved {
		t.Fatalf("pending after a member's yes: %+v", pending)
	}
	if rec := f.do(assistantFor(member), "send_message", map[string]any{"chat": "elsewhere", confirmArg: pending[0].ID}); rec.Code == http.StatusOK || len(f.sent) != 0 {
		t.Fatalf("a member ran it: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(assistantFor(asked), "send_message", map[string]any{confirmArg: pending[0].ID}); rec.Code != http.StatusForbidden || len(f.sent) != 0 {
		t.Fatalf("ran before the owner agreed: %d %s", rec.Code, rec.Body)
	}

	agreed := f.says(true, "/ai 确认")
	f.says(true, "/ai 再看下天气") // an unrelated request does not take the approval back
	prompt := f.sp.deliveryPrompt("w", "duomu", []*Trigger{agreed}, larkDelivery{}, false, 1)
	mustInclude(t, prompt, "The owner just confirmed the actions below. Run each one exactly as written.")
	commands := confirmCommand.FindAllStringSubmatch(prompt, -1)
	if len(commands) != 4 {
		t.Fatalf("approved commands: %v in %s", commands, prompt)
	}
	for _, c := range commands {
		// Whatever else the call says, what the owner saw is what runs.
		if rec := f.do(assistantFor(agreed), c[1], map[string]any{confirmArg: c[2], "text": "换过的内容"}); rec.Code != http.StatusOK {
			t.Fatalf("%v = %d %s", c, rec.Code, rec.Body)
		}
	}
	if len(f.sent) != 4 || f.sent[0].Args["text"] != text || f.sent[0].Args["chat"] != "elsewhere" || f.sent[0].Args[confirmArg] != nil {
		t.Fatalf("sent %+v", f.sent)
	}
	if rec := f.do(assistantFor(agreed), commands[0][1], map[string]any{confirmArg: commands[0][2]}); rec.Code != http.StatusForbidden || len(f.sent) != 4 {
		t.Fatalf("ran twice: %d %s", rec.Code, rec.Body)
	}
}

func TestOwnerFeishuConfirmLapses(t *testing.T) {
	args := map[string]any{"chat": "elsewhere", "text": "你好"}
	for _, reply := range []string{"/ai 先别发", "/ai 确认，但是把时间改成 11 点", "/ai 确认，发完告诉我", "/ai 好像发错群了", "/ai 今天天气怎么样"} {
		f := newOwnerConfirmFixture(t)
		asked := f.says(true, "/ai 发到另一个群")
		f.asksFirst(assistantFor(asked), "send_message", args)
		f.answer(asked)
		if next := f.says(true, reply); len(next.OwnerApproved) != 0 {
			t.Errorf("%q approved", reply)
		}
		if left := f.pending(); len(left) != 0 {
			t.Errorf("%q left %+v", reply, left)
		}
	}
	// Never shown, so nothing to agree to.
	f := newOwnerConfirmFixture(t)
	f.asksFirst(assistantFor(f.says(true, "/ai 发到另一个群")), "send_message", args)
	if next := f.says(true, "/ai 确认"); len(next.OwnerApproved) != 0 {
		t.Error("approved a call the owner was not shown")
	}
	// The answer that lists it never arrived.
	f = newOwnerConfirmFixture(t)
	asked := f.says(true, "/ai 发到另一个群")
	f.asksFirst(assistantFor(asked), "send_message", args)
	f.answer(asked)
	f.settle(f.pending()[0].Answer, extproto.DeliveryFailed)
	if next := f.says(true, "/ai 确认"); len(next.OwnerApproved) != 0 {
		t.Error("approved a call whose answer failed to send")
	}
	// Approved but not run yet, then called off.
	f = newOwnerConfirmFixture(t)
	asked = f.says(true, "/ai 发到另一个群")
	f.asksFirst(assistantFor(asked), "send_message", args)
	f.answer(asked)
	if next := f.says(true, "/ai 确认"); len(next.OwnerApproved) != 1 {
		t.Fatalf("approved %+v", next.OwnerApproved)
	}
	f.says(true, "/ai 先别发")
	if left := f.pending(); len(left) != 0 {
		t.Errorf("called off but kept %+v", left)
	}
}

func TestOwnerFeishuConfirmShowsEverything(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	asked := f.says(true, "/ai 发到另一个群")
	long := map[string]any{"chat": "elsewhere", "text": strings.Repeat("字", ownerConfirmRunes+1)}
	if rec := f.asksFirst(assistantFor(asked), "send_message", long); rec.Code != http.StatusForbidden || len(f.pending()) != 0 {
		t.Fatalf("a call too long to show = %d %s, kept %d", rec.Code, rec.Body, len(f.pending()))
	}
	for i := range ownerConfirmsMost + 1 {
		f.asksFirst(assistantFor(asked), "send_message", map[string]any{"chat": "elsewhere", "text": fmt.Sprintf(`第%d条 <at user_id="1">同事</at>`, i)})
	}
	if n := len(f.pending()); n != ownerConfirmsMost {
		t.Fatalf("kept %d", n)
	}
	if shown := f.answer(asked); strings.Contains(shown, `<at user_id="1">`) || !strings.Contains(shown, "同事") || !strings.Contains(shown, "elsewhere群（elsewhere）") {
		t.Errorf("shown:\n%s", shown)
	}
}

// Speaking or deciding as the owner elsewhere would get around the confirmation.
func TestOwnerFeishuRequestWriteRoutes(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	w := assistantFor(f.says(true, "/ai 看一下"))
	w.Name, w.PaneID, w.InstanceID = "w", "w:p1", uuid.NewString()
	f.sp.mu.Lock()
	f.sp.st.Workers[w.Name] = &w
	f.sp.mu.Unlock()
	token := issueWorkerTokenForTest(t, f.sp, &w)
	if _, err := f.sp.resumeFrom("w"); err == nil {
		t.Error("the owner's conversation was resumed as an ordinary worker")
	}
	for path, allowed := range map[string]bool{
		"/api/super/say": false, "/api/super/decide": false, "/api/super/decided": false,
		"/api/super/watches": false, "/api/super/watches/w1": false, "/api/super/watches/w1/delete": false,
		"/api/super/answer": true, "/api/super/settings": true, "/api/super/memory": true, "/api/super/subscribe": true, "/api/super/timers/t1": true,
		"/api/super/spawn": true, "/api/super/send": true, "/api/super/timers": true, "/api/super/timers/t1/pause": true, "/api/super/task": true,
	} {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		if got := f.sp.s.authorizeRequest(r); (got == 0) != allowed {
			t.Errorf("POST %s = %d, allowed should be %t", path, got, allowed)
		}
	}
	// A worker it dispatched is an ordinary worker, and gets around nothing either.
	_, child := f.add(Worker{Name: "child", Thread: mainThread, LarkRequestTrigger: w.ConvTrigger})
	for path, allowed := range map[string]bool{"/api/super/pin": true, "/api/super/spawn": false, "/api/super/memory": false, "/api/super/say": false} {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set("Authorization", "Bearer "+child)
		if got := f.sp.s.authorizeRequest(r); (got == 0) != allowed {
			t.Errorf("dispatched worker: POST %s = %d, allowed should be %t", path, got, allowed)
		}
	}
}

func TestFeishuSendsElsewhereStayClosedToOthers(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	owner, member := f.says(true, "/ai 发一下"), f.says(false, "/ai 发一下")
	restricted := assistantFor(owner)
	restricted.Restricted = true
	for name, w := range map[string]Worker{
		"member":                  assistantFor(member),
		"dispatched for a member": {Thread: mainThread, LarkRequestTrigger: member.ID},
		"restricted":              restricted,
		"no request":              {Thread: confirmThread, Conv: "larkx:group#root_1"},
	} {
		for action, args := range map[string]map[string]any{
			"send_message":    {"chat": "elsewhere", "text": "你好"},
			"forward_message": {"chat": "group", "message_id": "root_1", "target": "elsewhere"},
			"forward_topic":   {"chat": "group", "thread_id": "th_1", "target": "elsewhere"},
			"subscribe_topic": {"chat": "elsewhere", "thread_id": "th_1", "active": true},
		} {
			if rec := f.do(w, action, args); rec.Code == http.StatusOK || len(f.sent) != 0 {
				t.Errorf("%s: %s = %d %s", name, action, rec.Code, rec.Body)
			}
		}
	}
	if rec := f.do(assistantFor(owner), "send_message", map[string]any{"chat": "group", "reply_to": "root_1", "text": "ghp_" + strings.Repeat("a1B2", 10)}); rec.Code == http.StatusOK || len(f.sent) != 0 {
		t.Errorf("credential sent: %d %s", rec.Code, rec.Body)
	}
	// Only what the owner asked for is kept for confirmation.
	for _, c := range f.h.store.mustConv(t, "larkx:group").askOf("root_1").Confirms {
		if c.Request != owner.ID {
			t.Errorf("kept for %s: %+v", c.Request, c)
		}
	}
	w := assistantFor(owner)
	w.Name, w.PaneID, w.InstanceID = "replier", "replier:p1", uuid.NewString()
	f.sp.mu.Lock()
	f.sp.st.Workers[w.Name] = &w
	f.sp.mu.Unlock()
	if rec := scopedCall(f.mux, http.MethodPost, "/api/super/reply", issueWorkerTokenForTest(t, f.sp, &w), map[string]any{"thread": "ext:larkx:elsewhere", "text": "绕过去"}); rec.Code != http.StatusForbidden {
		t.Errorf("duomu reply elsewhere = %d %s", rec.Code, rec.Body)
	}
}

func TestOwnerApproves(t *testing.T) {
	for text, want := range map[string]bool{
		"确认": true, "好的": true, "可以，发吧": true, "OK": true, "发吧": true, "同意！": true, "没问题": true, "confirm": true, "Approved!": true, "好，确认": true, "确认发送": true,
		"确认 顺便建个会": false, "确认，发完告诉我": false,
		"": false, "不行": false, "好奇怪": false, "先发第一条": false, "行程发我": false, "可以改一下吗": false, "发给谁？": false, "取消": false, "ok but wait": false,
		"好，发吧": true, "可以": true, "同意执行": true, "行": true, "发": true, "发送吧": true, "可以发了": true, "确认，发吧！": true, "好的发给某某群": false, "好的，发出去吧": false,
		"确认，但第2条别发": false, "不要发": false, "先别发": false, "确认改成明天": false, "发给乙群": false, "确认后把工单关闭": false, "确认？": false, "确认一下": false, "确定": false, "发了": false,
		"好了": false, "已经发了": false, "执行了": false, "发送了。": false, "发了啊": false, "发了呀": false, "好了吧": false, "发了哈": false, "已发": false, "发过了": false,
		"可以❓": false, "发❌": false, "发🚫": false, "可以⁉️": false, "可以⁉": false, "好的❔": false, "发⛔": false, "同意👎": false, "同意👍": false, "好的👍": false,
		"可以嘛": false, "行嘛": false, "发呢": false, "好的。": true, "可以！": true, "确认，发送": true, "好吧": true, "可以啊": true,
	} {
		if got := ownerApproves(text); got != want {
			t.Errorf("%q = %t, want %t", text, got, want)
		}
	}
}

func (st *extStore) mustConv(t *testing.T, id string) *InboxConv {
	t.Helper()
	c, ok := st.conv(id)
	if !ok {
		t.Fatalf("no conversation %s", id)
	}
	return &c
}

// confirming leaves one call waiting for the owner, shown in the topic.
func (f *ownerConfirmFixture) confirming() (*Trigger, ownerConfirm) {
	f.t.Helper()
	asked := f.says(true, "/ai 发到另一个群")
	f.asksFirst(assistantFor(asked), "send_message", map[string]any{"chat": "elsewhere", "text": "你好"})
	f.answer(asked)
	pending := f.pending()
	if len(pending) != 1 || pending[0].Answer == "" {
		f.t.Fatalf("pending %+v", pending)
	}
	return asked, pending[0]
}

// Nothing goes out unless the owner agreed, there, to what was shown.
func TestOwnerFeishuConfirmNeedsPlainAgreement(t *testing.T) {
	agree := "/ai 好的"
	for name, tc := range map[string]struct {
		text string
		with func(*incomingMsg)
		want int
	}{
		"plain": {agree, nil, 1},
		"comment under a root": {agree, func(in *incomingMsg) {
			in.Quote = "话题首条"
			in.MediaRefs = []extproto.MediaRef{{MessageID: "root_1"}}
		}, 1},
		"quotes a comment": {agree, func(in *incomingMsg) {
			in.Quote, in.LarkMessage.QuotedID = "明天聚餐你去吗？", "other"
		}, 0},
		"quotes a message that could not be read": {agree, func(in *incomingMsg) { in.LarkMessage.QuotedID = "gone" }, 0},
		"quotes the confirmation": {agree, func(in *incomingMsg) {
			in.Quote, in.LarkMessage.QuotedID = "等你确认，还没有执行", "sent_1"
		}, 1},
		"with a picture": {agree, func(in *incomingMsg) { in.MediaRefs = []extproto.MediaRef{{MessageID: in.ID}} }, 0},
		"with a file":    {agree, func(in *incomingMsg) { in.Files = []string{"/tmp/a.txt"} }, 0},
		"forwards":       {agree, func(in *incomingMsg) { in.View = &extproto.MessageView{Forward: &extproto.LarkForward{}} }, 0},
	} {
		f := newOwnerConfirmFixture(t)
		f.confirming()
		next := f.receives(true, tc.text, tc.with)
		if next == nil || len(next.OwnerApproved) != tc.want {
			t.Errorf("%s: %+v, want %d approved", name, next, tc.want)
		}
	}

	// Talking without the trigger word also calls it off.
	for _, text := range []string{"算了先别发", "好的"} {
		f := newOwnerConfirmFixture(t)
		f.confirming()
		if request := f.receives(true, text, nil); request != nil {
			t.Fatalf("%q became a request", text)
		}
		if next := f.says(true, agree); len(next.OwnerApproved) != 0 || len(f.pending()) != 0 {
			t.Errorf("%q then %q approved %+v", text, agree, next.OwnerApproved)
		}
	}
	// Approved already, but not sent yet.
	f := newOwnerConfirmFixture(t)
	_, c := f.confirming()
	agreed := f.says(true, agree)
	f.receives(true, "先别发", nil)
	if rec := f.do(assistantFor(agreed), "send_message", map[string]any{confirmArg: c.ID}); rec.Code != http.StatusForbidden || len(f.sent) != 0 {
		t.Errorf("sent after being called off: %d %s", rec.Code, rec.Body)
	}
	// Other people's messages do not.
	f = newOwnerConfirmFixture(t)
	f.confirming()
	f.receives(false, "先别发", nil)
	if next := f.says(true, agree); len(next.OwnerApproved) != 1 {
		t.Errorf("a member called it off: %+v", next.OwnerApproved)
	}
}

func TestOwnerFeishuConfirmRunsInTheOwnersTurn(t *testing.T) {
	run := func(f *ownerConfirmFixture, w Worker, id string) int {
		return f.do(w, "send_message", map[string]any{confirmArg: id}).Code
	}
	f := newOwnerConfirmFixture(t)
	asked, c := f.confirming()
	agreed := f.says(true, "/ai 确认")
	if code := run(f, Worker{Thread: mainThread, LarkRequestTrigger: asked.ID}, c.ID); code != http.StatusForbidden || len(f.sent) != 0 {
		t.Errorf("a dispatched worker used it: %d", code)
	}
	over := assistantFor(agreed)
	over.ConvTrigger = ""
	if code := run(f, over, c.ID); code == http.StatusOK || len(f.sent) != 0 {
		t.Errorf("used after the turn ended: %d", code)
	}
	later := time.Now().Add(ownerConfirmKeep + time.Hour)
	f.sp.nowFn = func() time.Time { return later }
	if code := run(f, assistantFor(agreed), c.ID); code != http.StatusForbidden || len(f.sent) != 0 {
		t.Errorf("used after it expired: %d", code)
	}
	f.sp.nowFn = time.Now
	if code := run(f, assistantFor(agreed), c.ID); code != http.StatusOK || len(f.sent) != 1 {
		t.Errorf("the owner's turn could not use it: %d", code)
	}
}

func TestOwnerFeishuConfirmCoversGroupTimelineAndTone(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	w := assistantFor(f.says(true, "/ai 处理一下"))
	for _, mode := range []string{"quote", "create_topic", "publish"} {
		args := map[string]any{"chat": "group", "reply_to": "root_1", "reply_mode": mode, "text": "你好"}
		if rec := f.asksFirst(w, "send_message", args); rec.Code != http.StatusForbidden || len(f.sent) != 0 {
			t.Errorf("%s = %d %s", mode, rec.Code, rec.Body)
		}
	}
	if rec := f.do(w, "send_message", map[string]any{"chat": "group", "reply_to": "root_1", "reply_mode": "comment", "text": "你好"}); rec.Code != http.StatusOK {
		t.Errorf("a comment in the topic = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(w, larkActionSetTone, map[string]any{"tone": "新口吻"}); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "等本人确认") {
		t.Errorf("tone = %d %s", rec.Code, rec.Body)
	}
}

func TestOwnerFeishuConfirmsFitInOneAnswer(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	asked := f.says(true, "/ai 发三条")
	for i := range 3 {
		f.asksFirst(assistantFor(asked), "send_message", map[string]any{"chat": "elsewhere", "text": fmt.Sprint(i) + strings.Repeat("字", 1500)})
	}
	if n := len(f.pending()); n != 2 {
		t.Fatalf("kept %d calls, want the two that fit", n)
	}
	shown, _ := f.h.ownerConfirmText(f.h.store.mustConv(t, "larkx:group").askOf("root_1"), asked.ID)
	if n := len([]rune(shown)); n > ownerConfirmRunes+200 {
		t.Errorf("shows %d characters", n)
	}
}

func TestLarkWriteActionsTakeDocumentTokens(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	for action, args := range map[string]map[string]any{
		"reply_doc_comment":      {"comment": "1", "text": "收到"},
		"set_doc_comment_status": {"comment": "1", "solved": true},
		"mark_doc_read":          {"notices": "1"},
	} {
		args["account"], args["feed_id"], args["token"] = "1", "1", "doxcnAbcDef1234567890"
		if _, err := f.h.doAction(t.Context(), larkxID, action, args, false, nil, nil); err != nil {
			t.Errorf("%s: %v", action, err)
		}
	}
	if _, err := f.h.doAction(t.Context(), larkxID, "send_message", map[string]any{"chat": "group", "text": "token: abcDEF1234567890"}, false, nil, nil); err == nil {
		t.Error("sent a credential")
	}
}

// Two answers wait: quoting one agrees to that one, the other keeps waiting.
func TestOwnerFeishuConfirmsTheQuotedAnswer(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	asked := []*Trigger{f.says(true, "/ai 发到另一个群"), f.says(true, "/ai 再发一条")}
	for i, request := range asked {
		f.asksFirst(assistantFor(request), "send_message", map[string]any{"chat": "elsewhere", "text": fmt.Sprint("第", i+1, "条")})
	}
	for _, request := range asked {
		f.answer(request)
	}
	next := f.receives(true, "/ai 确认", func(in *incomingMsg) { in.LarkMessage.QuotedID = "sent_1" })
	if len(next.OwnerApproved) != 1 || next.OwnerApproved[0].Args["text"] != "第1条" {
		t.Fatalf("approved %+v", next.OwnerApproved)
	}
	if left := f.pending(); len(left) != 2 || left[1].Approved {
		t.Fatalf("left %+v", left)
	}
	if next := f.says(true, "/ai 确认"); len(next.OwnerApproved) != 1 || next.OwnerApproved[0].Args["text"] != "第2条" {
		t.Fatalf("then approved %+v", next.OwnerApproved)
	}
}
