package duomu

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/TaoSama/duomu/internal/extproto"
)

// directConfirm drives the whole way in: a message arrives, the fake connector
// gets the calls and the answers. Nobody plays the assistant.
type directConfirm struct {
	*ownerConfirmFixture
	mu      sync.Mutex
	calls   []extproto.ActionsDo
	checked int // of calls, how many it checked first
	replies []extproto.Send
	fail    map[string]error // by the text sent
	sent    map[string]bool  // refs the connector holds a receipt for
	digest  string
	old     bool // the connector knows nothing of digests or accounts
	account string
	refuses error // what it answers before doing anything

	beforeRun  func()  // runs as the connector takes a call the hub runs
	replyFails []error // what the next replies to the owner fail with
	sends      int     // replies tried
	tried      []string
	duringSend func()       // runs before the connector answers a send
	reads      func() error // what reading a message back fails with
	shownAt    string       // when the chat app has the message read back
}

func newDirectConfirm(t *testing.T) *directConfirm {
	d := &directConfirm{fail: map[string]error{}, sent: map[string]bool{}, digest: "d1", account: "feishu:u1"}
	f := &ownerConfirmFixture{t: t}
	f.sp, f.h, _, f.mux, _ = newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		switch method {
		case extproto.MActionsDo:
			var req extproto.ActionsDo
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if d.old && (req.Name == "file_digests" || req.Name == runConfirmedAction) {
				return nil, extproto.Errorf(errUnknownAction, "未知的飞书动作：%s", req.Name)
			}
			if req.Name == runConfirmedAction {
				if run := d.beforeRun; run != nil {
					d.beforeRun = nil
					run()
				}
				if d.refuses != nil {
					return nil, d.refuses
				}
				if req.Args["account"] != d.account {
					return nil, extproto.Errorf(errAccountChanged, "飞书本人账号已变更")
				}
				digests := req.Args["digests"]
				req.Name, req.Args = req.Args["action"].(string), req.Args["args"].(map[string]any)
				if sendsFiles(req.Name) && digests != d.digest {
					return nil, extproto.Errorf(extproto.ErrInvalidParams, "文件内容在确认之后变了")
				}
				d.checked++
			}
			if req.Name == "file_digests" {
				return extproto.ActionResult{Text: d.digest}, nil
			}
			if req.Name == "read_message" {
				if d.reads != nil {
					if err := d.reads(); err != nil {
						return nil, err
					}
				}
				return extproto.ActionResult{Items: []json.RawMessage{json.RawMessage(`{"text":"/ai 确认","at":"` + d.shownAt + `"}`)}}, nil
			}
			d.calls = append(d.calls, req)
			if d.duringSend != nil {
				d.duringSend()
			}
			text, _ := req.Args["text"].(string)
			item, _ := json.Marshal(extproto.SendResult{MessageID: "m_" + req.RequestID})
			return extproto.ActionResult{Text: "ok", Items: []json.RawMessage{item}}, d.fail[text]
		case extproto.MStatus:
			return extproto.Status{State: extproto.StateOK, AccountID: d.account}, nil
		case extproto.MChannelSend:
			var req extproto.Send
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			d.sends++
			d.tried = append(d.tried, req.Text)
			if len(d.replyFails) > 0 {
				err := d.replyFails[0]
				d.replyFails = d.replyFails[1:]
				return nil, err
			}
			d.replies = append(d.replies, req)
			return extproto.SendResult{MessageID: "reply"}, nil
		case extproto.MChannelSendStatus:
			var req extproto.SendStatusRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if d.sent[req.Ref] {
				return extproto.SendStatusResult{State: extproto.DeliverySent, MessageID: "m"}, nil
			}
			return extproto.SendStatusResult{State: extproto.SendStatusNotFound}, nil
		}
		return struct{}{}, nil
	})
	for _, chat := range []string{"group", "elsewhere"} {
		putLarkActionConv(t, f.sp, f.h, InboxConv{ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Name: chat + "群", Kind: chatGroup, On: true, Anyone: true, LarkPublicEpoch: 1})
	}
	r := f.h.run(larkxID)
	r.mu.Lock()
	r.status.State, r.status.AccountID = extproto.StateOK, d.account
	r.mu.Unlock()
	d.ownerConfirmFixture = f
	return d
}

type directCall struct {
	action string
	args   map[string]any
}

func sendElsewhere(text string) directCall {
	return directCall{"send_message", map[string]any{"chat": "elsewhere", "text": text}}
}

// asks has the assistant ask for the calls and the owner see the answer.
func (d *directConfirm) asks(request string, calls ...directCall) *Trigger {
	d.t.Helper()
	d.forget()
	asked := d.says(true, request)
	for _, c := range calls {
		d.asksFirst(assistantFor(asked), c.action, c.args)
	}
	d.answer(asked)
	d.waitReply()
	d.forget()
	return asked
}

func (d *directConfirm) forget() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls, d.replies, d.sends, d.tried = nil, nil, 0, nil
}

// arrives delivers the owner's message as the connector does.
func (d *directConfirm) arrives(text string) string {
	d.t.Helper()
	no, yes := false, true
	in := incomingMsg{Chat: "group", ChatKind: chatGroup, ID: uuid.NewString(), Mine: true, Topic: "root_1", Text: text, At: time.Now(),
		Live: true, OtherMention: &no, HumanSender: &yes}
	in.SentAt = in.At
	if err := d.h.incoming(d.h.cat[larkxID], in); err != nil {
		d.t.Fatal(err)
	}
	return in.ID
}

func (d *directConfirm) request(message string) Trigger {
	d.t.Helper()
	d.sp.mu.Lock()
	defer d.sp.mu.Unlock()
	for _, t := range d.sp.st.Triggers {
		if t.Ref == message {
			return *t
		}
	}
	d.t.Fatalf("no request for %s", message)
	return Trigger{}
}

func (d *directConfirm) texts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, c := range d.calls {
		text, _ := c.Args["text"].(string)
		out = append(out, text)
	}
	return out
}

func (d *directConfirm) waitReply() string {
	d.t.Helper()
	var text string
	waitFor(d.t, "the outcome told in the chat", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.replies) == 0 {
			return false
		}
		text = strings.TrimSuffix(d.replies[0].Text, "\n\n"+d.replies[0].Footer) // the footer has its own test
		return true
	})
	return text
}

func (d *directConfirm) waitStatus(message, status string) Trigger {
	d.t.Helper()
	waitFor(d.t, "request "+status, func() bool { return d.request(message).Status == status })
	return d.request(message)
}

func TestOwnerConfirmRunsWithoutTheAssistant(t *testing.T) {
	d := newDirectConfirm(t)
	const text = "明天 10 点上线，  <b>别</b>迟到\n第二行"
	d.asks("/ai 发到elsewhere群："+text, sendElsewhere(text))
	id := d.arrives("/ai 确认")
	reply := d.waitReply()
	if !strings.Contains(reply, "elsewhere群") || !strings.Contains(reply, "已成功") {
		t.Errorf("told %q", reply)
	}
	d.waitStatus(id, "delivered") // nothing left for the assistant
	if got := d.texts(); len(got) != 1 || got[0] != text || d.calls[0].Args["chat"] != "elsewhere" || len(d.calls[0].Args) != 2 {
		t.Fatalf("sent %+v", d.calls)
	}
	if d.replies[0].ReplyTo != id {
		t.Errorf("answered %q, want the message that approved it", d.replies[0].ReplyTo)
	}
	// Approving again has nothing left to run.
	second := d.arrives("/ai 确认")
	if got := d.request(second); got.Status != "queued" || len(got.OwnerApproved) != 0 || len(d.texts()) != 1 {
		t.Fatalf("a second yes: %+v, sent %v", got, d.texts())
	}
}

func TestOwnerConfirmReportsEachOutcome(t *testing.T) {
	d := newDirectConfirm(t)
	d.fail["二"] = extproto.Errorf(extproto.ErrCannotSend, "对方已离职")
	d.fail["三"] = extproto.Errorf(extproto.ErrUncertain, "没收到回执")
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"), sendElsewhere("二"), sendElsewhere("三"), sendElsewhere("四"))
	id := d.arrives("/ai 确认")
	reply := d.waitReply()
	if got := strings.Join(d.texts(), ""); got != "一二三" {
		t.Fatalf("ran %q", got)
	}
	lines := strings.Split(reply, "\n")
	var got []string
	for _, l := range lines {
		for _, state := range []string{"已成功", "失败，没有执行", "结果不明"} {
			if strings.Contains(l, state) {
				got = append(got, l[:1]+state)
				break // the reason may name another state
			}
		}
	}
	if strings.Join(got, " ") != "1已成功 2失败，没有执行 3结果不明 4失败，没有执行" || !strings.Contains(reply, "对方已离职") ||
		!strings.Contains(reply, "4. 发消息（elsewhere群）：失败，没有执行。原因：前面的发消息（elsewhere群）“三”结果不明，排在它后面的都没有执行。请先到飞书会话“elsewhere群”核对，再重新提") {
		t.Errorf("told %q", reply)
	}
	if left := d.pending(); len(left) != 0 {
		t.Errorf("still approved: %+v", left)
	}
	d.waitStatus(id, "delivered")
}

// Once the calls ran, the assistant gets the outcome only if the task goes on.
func TestOwnerConfirmWakesTheAssistantForTheRest(t *testing.T) {
	for request, goesOn := range map[string]bool{
		"/ai 发给elsewhere群":             false,
		"/ai 发给elsewhere群。":            false,
		"/ai 发给elsewhere群，明天上午十点催他们交表": true,
		"/ai 发给elsewhere群 催他们交表":       true,
		"/ai 明天上午十点发给elsewhere群":       true,
		"/ai 先发给elsewhere群、再拉个会":       true,
		"/ai 把今天的进展整理一下，发到elsewhere群":  true, // cannot tell
		"/ai 跟elsewhere群说，我明天晚点到":      true, // names no send
		"/ai 发给elsewhere群，然后把话题收尾":     true,
		"/ai 发给elsewhere群，把他们的回复告诉我":   true,
		"/ai 发给elsewhere群，查下上周的数据":     true,
		"/ai 发给elsewhere群\n更新文档":       true,
		"/ai 就按这个发":                    true, // the steps are in an earlier request
		"/ai 好":                        true,
		"/ai send it to the team":      true, // in words it cannot read
		"/ai 发给项目群后把工单关闭":              true, // a second step without a mark between
		"/ai 把工单关闭发给elsewhere群":        true,
		"/ai 发给elsewhere群里的人看看":        true,
		"/ai 发给elsewhere群吧":            false, // by its name
		"/ai 发到 elsewhere":             false, // by its id
		"/ai 发两条给elsewhere群":           true,
		"/ai 帮我发给elsewhere群":           true,
		"/ai 发给小王后抄给elsewhere群":        true,
	} {
		d := newDirectConfirm(t)
		d.asks(request, sendElsewhere("你好"))
		id := d.arrives("/ai 确认")
		reply := d.waitReply()
		if len(d.texts()) != 1 {
			t.Fatalf("%q sent %v", request, d.texts())
		}
		if !goesOn {
			d.waitStatus(id, "delivered")
			continue
		}
		got := d.waitStatus(id, "queued")
		prompt := d.sp.deliveryPrompt("w", "duomu", []*Trigger{&got}, larkDelivery{}, false, 1)
		if !strings.Contains(prompt, reply) || strings.Contains(prompt, confirmArg+"=") {
			t.Errorf("%q: the assistant got\n%s", request, prompt)
		}
	}
}

// Calls the hub does not run itself, alone or among others, go to the assistant.
func TestOwnerConfirmLeavesOtherActionsToTheAssistant(t *testing.T) {
	for _, other := range []directCall{
		{"urgent_message", map[string]any{"chat": "group", "message_id": "m1"}},
		{"edit_message", map[string]any{"chat": "elsewhere", "message_id": "m1", "text": "改后"}},
	} {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("你好"), other)
		got := d.request(d.arrives("/ai 确认"))
		prompt := d.sp.deliveryPrompt("w", "duomu", []*Trigger{&got}, larkDelivery{}, false, 1)
		if got.Status != "queued" || strings.Count(prompt, confirmArg+"=") != 2 || len(d.texts()) != 0 {
			t.Fatalf("%s: %s, ran %v:\n%s", other.action, got.Status, d.texts(), prompt)
		}
	}
}

// What the hub sent for the owner comes back as the owner's own message, which
// must not start another request whatever its footer says.
func TestOwnerConfirmKnowsItsOwnMessage(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("/ai 是触发词"))
	d.arrives("/ai 确认")
	d.waitReply()
	if !d.ours("m_" + d.calls[0].RequestID) {
		t.Error("the message was not known by its id")
	}
}

func (d *directConfirm) ours(message string) bool {
	d.t.Helper()
	ours, err := d.h.ours(convID(larkxID, "elsewhere"), message, "/ai 别的话", "")
	if err != nil {
		d.t.Fatal(err)
	}
	return ours
}

// What the hub sends and what it reports carry the footer of the answer that
// asked, but for the time taken, and none when the rule it came in under says so.
func TestOwnerConfirmFooterIsTheAnswers(t *testing.T) {
	for _, tc := range []struct {
		name, setting string
		run           runInfo
		off           bool
		want          string // of the answer, without the time taken
	}{
		{name: "default", run: runInfo{Agent: "Codex", Model: "GPT-5.4"}, want: "🤖 AI 代答，仅供参考 · Codex · GPT-5.4"},
		{name: "own template", setting: "小助手代笔 · {agent} · {model} · {effort} · {machine} · {by}",
			run: runInfo{Agent: "Codex", Model: "GPT-5.4", Effort: "high", Machine: "m1"}, want: "小助手代笔 · Codex · GPT-5.4 · high · m1 · you"},
		{name: "model unknown", run: runInfo{Agent: "Codex"}, want: "🤖 AI 代答，仅供参考 · Codex"},
		{name: "nothing known", want: "🤖 AI 代答，仅供参考"},
		{name: "rule off", run: runInfo{Agent: "Codex", Model: "GPT-5.4"}, off: true},
	} {
		for request, wantKind := range map[string]string{
			"/ai 发给elsewhere群":             extproto.KindAnswer,
			"/ai 发给elsewhere群，明天上午十点催他们交表": extproto.KindProgress, // the assistant goes on
		} {
			t.Run(tc.name+request, func(t *testing.T) {
				d := newDirectConfirm(t)
				d.sp.mu.Lock()
				d.sp.st.Settings.ExtFooter = tc.setting
				d.sp.mu.Unlock()
				asked := d.says(true, request)
				d.asksFirst(assistantFor(asked), "send_message", sendElsewhere("你好").args)
				answer := d.answers(asked, "准备好了", tc.run)
				d.waitReply()
				d.forget()
				d.sp.mu.Lock()
				asked.WatchNoAIFooter = tc.off
				d.sp.mu.Unlock()
				id := d.arrives("/ai 确认")
				d.waitReply()
				d.mu.Lock()
				sent, told := d.calls[0], d.replies[0]
				d.mu.Unlock()
				if o := d.h.store.out(told.Ref); o == nil || o.Kind != wantKind || o.Trigger != d.request(id).ID {
					t.Fatalf("told as %+v, want kind %s", o, wantKind)
				}
				if tc.off {
					if sent.Footer != "" || sent.Args["ai_footer"] != false || told.Footer != "" || strings.Contains(told.Text, "代答") {
						t.Fatalf("sent %+v, told %+v", sent, told)
					}
					return
				}
				for what, footer := range map[string]string{"answer": answer.Footer, "message": sent.Footer, "receipt": told.Footer} {
					if got := footerElapsed.ReplaceAllString(footer, ""); got != tc.want {
						t.Errorf("the %s ends in %q, want %q", what, footer, tc.want)
					}
				}
				if !strings.HasSuffix(told.Text, told.Footer) {
					t.Errorf("told %q without its footer", told.Text)
				}
			})
		}
	}
}

var footerElapsed = regexp.MustCompile(` · \d+秒$`)

// The assistant that goes on cannot run again what the hub ran, by the same
// approval or anew, while the rest of the task is still its to do.
func TestOwnerConfirmTheAssistantCannotRunItAgain(t *testing.T) {
	d := newDirectConfirm(t)
	d.fail["二"] = extproto.Errorf(extproto.ErrTimeout, "no answer")
	d.asks("/ai 整理一下，发给elsewhere群", sendElsewhere("一"), sendElsewhere("二"))
	got := d.waitStatus(d.arrives("/ai 确认"), "queued")
	d.waitReply()
	if len(got.OwnerDone) != 2 {
		t.Fatalf("remembers %+v", got.OwnerDone)
	}
	d.forget()
	for _, c := range got.OwnerDone {
		for _, args := range []map[string]any{c.Args, {confirmArg: c.ID}} {
			if rec := d.do(assistantFor(&got), c.Action, args); rec.Code == 200 {
				t.Errorf("%v ran again: %s", args, rec.Body)
			}
		}
	}
	if len(d.texts()) != 0 || len(d.pending()) != 0 {
		t.Fatalf("ran %v, asks again for %+v", d.texts(), d.pending())
	}
	d.asksFirst(assistantFor(&got), "send_message", sendElsewhere("三").args)
	if left := d.pending(); len(left) != 1 || left[0].Args["text"] != "三" {
		t.Errorf("another call must still be asked for: %+v", left)
	}
}

// Nor does its closing message repeat what the owner has been told.
func TestOwnerConfirmTheAssistantDoesNotRepeatTheOutcome(t *testing.T) {
	const outcome = "按你的确认处理完了。\n\n发消息（elsewhere群）：已成功"
	for answer, sent := range map[string]bool{
		ownerNothingLeft:              false,
		"「" + ownerNothingLeft + "」。": false,
		outcome:                       false,
		"发消息（elsewhere群）：已成功": false,
		outcome + "\n\n表也收齐了": true,
		"表收齐了，共 12 份":         true,
	} {
		d := newDirectConfirm(t)
		d.asks("/ai 整理一下，发给elsewhere群", sendElsewhere("一"))
		got := d.waitStatus(d.arrives("/ai 确认"), "queued")
		if reply := d.waitReply(); reply != outcome {
			t.Fatalf("told %q", reply)
		}
		waitFor(t, "the send remembered", func() bool { return d.request(got.Ref).OwnerTold != "" })
		waitFor(t, "the outcome delivered", func() bool {
			o := d.h.store.out(d.request(got.Ref).OwnerTold)
			return o != nil && o.State == extproto.DeliverySent
		})
		o, err := d.h.sendOut(got.Thread, answer, extproto.KindAnswer, runInfo{}, got.ID)
		if err != nil {
			t.Fatal(err)
		}
		if sent {
			waitFor(t, "the answer sent", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return len(d.replies) == 2 })
		} else if o.Ref != d.request(got.Ref).OwnerTold {
			t.Errorf("%q went out as %s", answer, o.Ref)
		}
		if answered, err := hasActiveTriggerAnswerExec(d.sp.db, o.Conv, got.ID); err != nil || !answered {
			t.Errorf("%q: the request still reads as unanswered (%v)", answer, err)
		}
		if n := len(d.replies); !sent && n != 1 {
			t.Errorf("%q: %d messages in the chat", answer, n)
		}
	}
}
