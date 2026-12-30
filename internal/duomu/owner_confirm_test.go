package duomu

import (
	"context"
	"encoding/json"
	"fmt"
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
}

const confirmThread = "ext:larkx:group#root_1"

func newOwnerConfirmFixture(t *testing.T) *ownerConfirmFixture {
	f := &ownerConfirmFixture{t: t}
	f.sp, f.h, _, f.mux, _ = newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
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
	no, yes := false, true
	in := incomingMsg{Chat: "group", ChatKind: chatGroup, ID: uuid.NewString(), Mine: owner, Topic: "root_1", Text: text, At: time.Now(),
		Live: true, OtherMention: &no, HumanSender: &yes}
	if !owner {
		in.Sender, in.SenderName = "member", "同事"
	}
	_, trigger, err := f.h.fileIncoming(f.h.cat[larkxID], in)
	if err != nil || trigger == nil {
		f.t.Fatalf("file %q: %v %v", text, trigger, err)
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

func (f *ownerConfirmFixture) answer(request *Trigger) string {
	f.t.Helper()
	o, err := f.h.sendOut(confirmThread, "准备好了", extproto.KindAnswer, runInfo{}, request.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	f.settle(o.Ref, extproto.DeliverySent)
	return o.Text
}

func (f *ownerConfirmFixture) settle(ref, state string) {
	f.t.Helper()
	o := f.h.store.out(ref)
	o.State, o.DoneAt = state, time.Now()
	if err := f.h.store.putOut(o); err != nil {
		f.t.Fatal(err)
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
			if rec := f.do(assistantFor(asked), c.action, c.args); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "等本人确认") {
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
		f.do(assistantFor(asked), "send_message", args)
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
	f.do(assistantFor(f.says(true, "/ai 发到另一个群")), "send_message", args)
	if next := f.says(true, "/ai 确认"); len(next.OwnerApproved) != 0 {
		t.Error("approved a call the owner was not shown")
	}
	// The answer that lists it never arrived.
	f = newOwnerConfirmFixture(t)
	asked := f.says(true, "/ai 发到另一个群")
	f.do(assistantFor(asked), "send_message", args)
	f.answer(asked)
	f.settle(f.pending()[0].Answer, extproto.DeliveryFailed)
	if next := f.says(true, "/ai 确认"); len(next.OwnerApproved) != 0 {
		t.Error("approved a call whose answer failed to send")
	}
	// Approved but not run yet, then called off.
	f = newOwnerConfirmFixture(t)
	asked = f.says(true, "/ai 发到另一个群")
	f.do(assistantFor(asked), "send_message", args)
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
	if rec := f.do(assistantFor(asked), "send_message", long); rec.Code != http.StatusForbidden || len(f.pending()) != 0 {
		t.Fatalf("a call too long to show = %d %s, kept %d", rec.Code, rec.Body, len(f.pending()))
	}
	for i := range ownerConfirmsMost + 1 {
		f.do(assistantFor(asked), "send_message", map[string]any{"chat": "elsewhere", "text": fmt.Sprintf(`第%d条 <at user_id="1">同事</at>`, i)})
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
		"/api/super/say": false, "/api/super/decide": false, "/api/super/answer": false, "/api/super/settings": false,
		"/api/super/memory": false, "/api/super/timers/t1": false, "/api/super/drafts/d1/send": false,
		"/api/super/spawn": true, "/api/super/send": true, "/api/super/timers": true, "/api/super/timers/t1/pause": true, "/api/super/task": true,
	} {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		if got := f.sp.s.authorizeRequest(r); (got == 0) != allowed {
			t.Errorf("POST %s = %d, allowed should be %t", path, got, allowed)
		}
	}
	rec := scopedCall(f.mux, http.MethodPost, "/api/super/timers", token, map[string]any{"at": "2099-01-01T10:00:00+08:00", "text": "发", "thread": "ext:larkx:elsewhere"})
	if rec.Code != http.StatusForbidden {
		t.Errorf("timer into another chat = %d %s", rec.Code, rec.Body)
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
		"for the owner":           {Thread: mainThread, LarkRequestTrigger: owner.ID},
	} {
		for action, args := range map[string]map[string]any{
			"send_message":    {"chat": "elsewhere", "text": "你好"},
			"forward_message": {"chat": "group", "message_id": "root_1", "target": "elsewhere"},
			"forward_topic":   {"chat": "group", "thread_id": "th_1", "target": "elsewhere"},
			"subscribe_topic": {"chat": "elsewhere", "thread_id": "th_1", "active": true},
		} {
			if name == "for the owner" && action == "subscribe_topic" {
				continue // changes only the owner's own subscription
			}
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
		"确认": true, "好的": true, "可以，发吧": true, "OK": true, "发吧": true, "同意！": true, "没问题": true, "好，确认": true, "确认发送": true,
		"确认 顺便建个会": false, "确认，发完告诉我": false,
		"": false, "不行": false, "好奇怪": false, "先发第一条": false, "行程发我": false, "可以改一下吗": false, "发给谁？": false, "取消": false, "ok but wait": false,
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
