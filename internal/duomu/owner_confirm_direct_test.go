package duomu

import (
	"context"
	"encoding/json"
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
	replies []extproto.Send
	fail    map[string]error // by the text sent
	sent    map[string]bool  // refs the connector holds a receipt for
	digest  string
	old     bool // the connector knows nothing of digests

	duringSend func()       // runs before the connector answers a send
	reads      func() error // what reading the approving message back fails with
}

func newDirectConfirm(t *testing.T) *directConfirm {
	d := &directConfirm{fail: map[string]error{}, sent: map[string]bool{}, digest: "d1"}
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
			hidden := req.Name == "file_digests" || strings.HasPrefix(req.Name, "send_checked_")
			if hidden && d.old {
				return nil, extproto.Errorf(errUnknownAction, "未知的飞书动作：%s", req.Name)
			}
			if hidden && req.Name != "file_digests" && req.Args["digests"] != d.digest {
				return nil, extproto.Errorf(extproto.ErrInvalidParams, "文件内容在确认之后变了")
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
				return extproto.ActionResult{Items: []json.RawMessage{json.RawMessage(`{"text":"/ai 确认"}`)}}, nil
			}
			d.calls = append(d.calls, req)
			if d.duringSend != nil {
				d.duringSend()
			}
			text, _ := req.Args["text"].(string)
			item, _ := json.Marshal(extproto.SendResult{MessageID: "m_" + req.RequestID})
			return extproto.ActionResult{Text: "ok", Items: []json.RawMessage{item}}, d.fail[text]
		case extproto.MStatus:
			return extproto.Status{State: extproto.StateOK}, nil
		case extproto.MChannelSend:
			var req extproto.Send
			if err := json.Unmarshal(raw, &req); err != nil {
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
	r.status.State = extproto.StateOK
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
	asked := d.says(true, request)
	for _, c := range calls {
		d.do(assistantFor(asked), c.action, c.args)
	}
	d.answer(asked)
	d.waitReply()
	d.mu.Lock()
	d.calls, d.replies = nil, nil
	d.mu.Unlock()
	return asked
}

// arrives delivers the owner's message as the connector does.
func (d *directConfirm) arrives(text string) string {
	d.t.Helper()
	no, yes := false, true
	in := incomingMsg{Chat: "group", ChatKind: chatGroup, ID: uuid.NewString(), Mine: true, Topic: "root_1", Text: text, At: time.Now(),
		Live: true, OtherMention: &no, HumanSender: &yes}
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
		text = d.replies[0].Text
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
	d.asks("/ai 发到另一个群："+text, sendElsewhere(text))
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
	d.asks("/ai 发四条给另一个群", sendElsewhere("一"), sendElsewhere("二"), sendElsewhere("三"), sendElsewhere("四"))
	id := d.arrives("/ai 确认")
	reply := d.waitReply()
	if got := strings.Join(d.texts(), ""); got != "一二三四" {
		t.Fatalf("ran %q", got)
	}
	lines := strings.Split(reply, "\n")
	var got []string
	for _, l := range lines {
		for _, state := range []string{"已成功", "失败，没有执行", "结果不明"} {
			if strings.Contains(l, state) {
				got = append(got, l[:1]+state)
			}
		}
	}
	if strings.Join(got, " ") != "1已成功 2失败，没有执行 3结果不明 4已成功" || !strings.Contains(reply, "对方已离职") {
		t.Errorf("told %q", reply)
	}
	d.waitStatus(id, "delivered")
}

// Once the calls ran, the assistant gets the outcome only if the task goes on.
func TestOwnerConfirmWakesTheAssistantForTheRest(t *testing.T) {
	for request, goesOn := range map[string]bool{
		"/ai 发给另一个群":              false,
		"/ai 把今天的进展整理一下，发到另一个群":   false,
		"/ai 跟另一个群说，我明天晚点到":       true, // names no send
		"/ai 发给另一个群，然后把话题收尾":      true,
		"/ai 发给另一个群，把他们的回复告诉我":    true,
		"/ai 发给另一个群，查下上周的数据":      true,
		"/ai 发给另一个群\n更新文档":        true,
		"/ai 就按这个发":               true, // the steps are in an earlier request
		"/ai 好":                   true,
		"/ai send it to the team": false,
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
		d.asks("/ai 发给另一个群", sendElsewhere("你好"), other)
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
	d.asks("/ai 发给另一个群", sendElsewhere("/ai 是触发词"))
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

// The footer is the owner's own, and follows the rule the request came in under.
func TestOwnerConfirmFooterFollowsTheSource(t *testing.T) {
	for _, off := range []bool{false, true} {
		d := newDirectConfirm(t)
		d.sp.mu.Lock()
		d.sp.st.Settings.ExtFooter = "—— 小助手代笔"
		d.sp.mu.Unlock()
		asked := d.asks("/ai 发给另一个群", sendElsewhere("你好"))
		d.sp.mu.Lock()
		asked.WatchNoAIFooter = off
		d.sp.mu.Unlock()
		d.arrives("/ai 确认")
		d.waitReply()
		call := d.calls[0]
		if off != (call.Args["ai_footer"] == false) || off != (call.Footer == "") || !off && call.Footer != "—— 小助手代笔" {
			t.Errorf("off=%v: footer %q, args %v", off, call.Footer, call.Args)
		}
	}
}
