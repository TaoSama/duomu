package duomu

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const fakeEmptyReceipt = "empty receipt" // the fake Feishu answers without a message

type draftEnv struct {
	t    *testing.T
	sp   *Super
	h    *extHost
	conv string
	mu   sync.Mutex
	out  []extproto.Send
	fail string // the error code the fake Feishu answers sends with

	roots   map[string]string  // comment → first message of its topic, as the fake Feishu knows it
	threads map[string]string  // message → its topic, once it has one
	topic   []extproto.Message // what the fake Feishu has in any topic
}

// newDraftEnv is a hub with a fake Feishu that has one group with one message.
func newDraftEnv(t *testing.T) *draftEnv {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	x := &draftEnv{t: t, sp: sp, h: h, conv: convID(larkxID, "g1")}
	m, _ := attachFakeLarkxPeer(t, h, func(method string, raw json.RawMessage) (any, error) {
		if method == extproto.MInboxLarkAction {
			var req extproto.InboxLarkActionRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Action == "topic" {
				return extproto.InboxLarkActionResult{Messages: x.topic}, nil
			}
			return extproto.InboxLarkActionResult{Messages: []extproto.Message{{ID: req.MessageID, LarkMessage: extproto.LarkMessage{RootID: x.roots[req.MessageID], ThreadID: x.threads[req.MessageID]}}}}, nil
		}
		if method != extproto.MChannelSend {
			return nil, nil
		}
		var send extproto.Send
		if err := json.Unmarshal(raw, &send); err != nil {
			return nil, err
		}
		x.mu.Lock()
		defer x.mu.Unlock()
		x.out = append(x.out, send)
		if x.fail == fakeEmptyReceipt {
			return nil, nil
		}
		if x.fail != "" {
			return nil, extproto.Errorf(x.fail, "send %s", x.fail)
		}
		return extproto.SendResult{MessageID: "sent" + send.Ref}, nil
	})
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	h.mu.Unlock()
	if _, _, err := h.fileIncoming(m, incomingMsg{Chat: "g1", ChatName: "发布值班群", ChatKind: chatGroup, ID: "m1", Sender: "u1",
		SenderName: "同事甲", Text: "今晚谁盯监控？", At: time.Now().Add(-time.Minute), Live: true}); err != nil {
		t.Fatal(err)
	}
	return x
}

func (x *draftEnv) draft(href, text string) string {
	x.t.Helper()
	e, _, err := x.sp.reply(mainThread, "替你起草了一条回复", "", nil, true, &inboxReminder{Href: href, Draft: text}, nil, "", "", "")
	if err != nil {
		x.t.Fatal(err)
	}
	return e.ID
}

func (x *draftEnv) reply(body map[string]any) *httptest.ResponseRecorder {
	b, err := json.Marshal(body)
	if err != nil {
		x.t.Error(err)
	}
	rec := httptest.NewRecorder()
	x.sp.s.inboxReply(rec, httptest.NewRequest("POST", "/api/inbox/reply", strings.NewReader(string(b))))
	return rec
}

// claim takes the draft as a request would that then never ends.
func (x *draftEnv) claim(id, text string) (ref string) {
	x.t.Helper()
	ref, err := x.sp.claimDraftSend(draftClaim{ReminderEntryID: id, DraftDirect: true}, text)
	if err != nil || ref == "" {
		x.t.Fatalf("claim: %q %v", ref, err)
	}
	return ref
}

func (x *draftEnv) sentTexts() []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []string
	for _, send := range x.out {
		out = append(out, send.Text)
	}
	return out
}

func (x *draftEnv) sentCount(text string) int {
	return strings.Count(strings.Join(x.sentTexts(), "\n"), text)
}

// state reads the draft as a page would, without naming fields of the store.
func (x *draftEnv) state(id string) (state, draft string) {
	x.t.Helper()
	x.sp.mu.Lock()
	e, _ := x.sp.entryLocked(id)
	b, err := json.Marshal(e.InboxReminder)
	x.sp.mu.Unlock()
	if err != nil {
		x.t.Fatal(err)
	}
	var got struct {
		Draft string `json:"draft"`
		Send  struct {
			State string `json:"state"`
		} `json:"send"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		x.t.Fatal(err)
	}
	return got.Send.State, got.Draft
}

func (x *draftEnv) pending(id string) bool {
	x.sp.mu.Lock()
	defer x.sp.mu.Unlock()
	for _, p := range x.sp.pendingLocked(time.Now()) {
		if p.ID == id {
			return true
		}
	}
	return false
}

func TestDraftSendsOnceAcrossTheChatAndTheInbox(t *testing.T) {
	x := newDraftEnv(t)
	const text = "收到，今晚我来盯。"
	id := x.draft("#/inbox/larkx/g1", text)
	if !x.pending(id) {
		t.Fatal("a new draft should wait on the human")
	}

	x.sp.mu.Lock()
	triggers := len(x.sp.st.Triggers)
	x.sp.mu.Unlock()

	// The button on two devices and the inbox composer, all at once.
	var ok, refused atomic.Int32
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			body := map[string]any{"id": x.conv, "text": text, "reminder_entry_id": id}
			if i%2 == 0 {
				body["draft_direct"] = true
			}
			switch rec := x.reply(body); rec.Code {
			case 200:
				ok.Add(1)
			case 409:
				refused.Add(1)
			default:
				t.Errorf("reply: %d %s", rec.Code, rec.Body)
			}
		})
	}
	wg.Wait()
	if n := x.sentCount(text); n != 1 || ok.Load() != 1 || refused.Load() != 5 {
		t.Fatalf("sent %d times, %d accepted, %d refused; want 1, 1, 5", n, ok.Load(), refused.Load())
	}
	// A retry after a lost answer is refused too, and says it already went out.
	rec := x.reply(map[string]any{"id": x.conv, "text": text, "reminder_entry_id": id, "draft_direct": true})
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_sent") {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
	if state, _ := x.state(id); state != "sent" {
		t.Fatalf("state = %q, want sent", state)
	}
	if x.pending(id) {
		t.Fatal("a sent draft still waits on the human")
	}
	x.sp.mu.Lock()
	woken := len(x.sp.st.Triggers)
	x.sp.mu.Unlock()
	if woken != triggers {
		t.Fatalf("sending queued %d events for an agent", woken-triggers)
	}
	// It survives a restart: the row in the database says the same.
	x.sp.flush()
	x.sp.mu.Lock()
	x.sp.st.Entries = nil
	x.sp.mu.Unlock()
	if state, _ := x.state(id); state != "sent" {
		t.Fatalf("stored state = %q, want sent", state)
	}
}

func TestDraftSendGitHubCommentOnce(t *testing.T) {
	x := newDraftEnv(t)
	g := x.attachGitHub()
	comment := func(id string) *httptest.ResponseRecorder { return x.comment(id, "Thanks!", false) }
	calls := func() int { return g.posted["Thanks!"] }
	fail := func(code string) {
		g.set(func() {
			g.fail, g.timeline = nil, nil
			if code != "" {
				g.fail = extproto.Errorf(code, "comment %s", code)
			}
		})
	}
	// The page names another item than the draft does: nothing is posted.
	if rec := comment(x.draft("#/inbox/github/owner%2Frepo%2343", "Thanks!")); rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_target") || calls() != 0 {
		t.Fatalf("another item: %d %s after %d calls", rec.Code, rec.Body, calls())
	}

	// Refused by GitHub: nothing went out, so it can be sent again.
	id := x.draft(pullRequest, "Thanks!")
	fail(extproto.ErrInvalidParams)
	if rec := comment(id); rec.Code != 400 {
		t.Fatalf("refused comment: %d %s", rec.Code, rec.Body)
	}
	if state, _ := x.state(id); state != "failed" || !x.pending(id) {
		t.Fatalf("refused comment: state = %q", state)
	}
	fail("")
	if rec := comment(id); rec.Code != 200 {
		t.Fatalf("comment: %d %s", rec.Code, rec.Body)
	}
	if rec := comment(id); rec.Code != 409 || calls() != 2 {
		t.Fatalf("second comment: %d %s after %d calls", rec.Code, rec.Body, calls())
	}
	if got := g.params; strings.Contains(got, "reminder") || strings.Contains(got, "direct") {
		t.Fatalf("the extension saw hub-only fields: %s", got)
	}

	// No answer: it may be out there, so it is never sent again by itself.
	id = x.draft(pullRequest, "Thanks!")
	fail(extproto.ErrUncertain)
	if rec := comment(id); !strings.Contains(rec.Body.String(), extproto.ErrUncertain) {
		t.Fatalf("uncertain comment: %d %s", rec.Code, rec.Body)
	}
	fail("")
	if rec := comment(id); rec.Code != 409 || calls() != 3 {
		t.Fatalf("after an uncertain comment: %d %s after %d calls", rec.Code, rec.Body, calls())
	}
	if state, _ := x.state(id); state != "uncertain" || !x.pending(id) {
		t.Fatalf("uncertain comment: state = %q", state)
	}
}

func (x *draftEnv) edit(body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	x.sp.s.inboxReminderEdit(rec, httptest.NewRequest("POST", "/api/inbox/reminder", strings.NewReader(body)))
	return rec
}

func (x *draftEnv) view(id string) draftView {
	x.t.Helper()
	rec := httptest.NewRecorder()
	x.sp.s.inboxReminderDrafts(rec, httptest.NewRequest("GET", "/api/inbox/reminders?ids="+id, nil))
	var res struct{ Drafts []draftView }
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || len(res.Drafts) != 1 {
		x.t.Fatalf("view: %v %s", err, rec.Body)
	}
	return res.Drafts[0]
}

// The button follows the footer rules of an automatic answer, read when it sends.
func TestDraftDirectSendFollowsTheFooterRules(t *testing.T) {
	const custom = "🤖 替我答的 · {agent} · {model} · {elapsed}"
	run := runInfo{Agent: "Codex", Model: "gpt-x"}
	on, off := map[string]any{"include_ai_footer": true}, map[string]any{"include_ai_footer": false}
	for _, tc := range []struct {
		name           string
		rule, laterSet map[string]any
		template       string
		channelOff     bool
		color          string
		run            runInfo
		want           string
	}{
		{name: "rule on", rule: on, run: run, want: "🤖 AI 代答，仅供参考 · Codex · gpt-x · 1分5秒"},
		{name: "rule off", rule: off, run: run},
		{name: "rule turned off after the draft", rule: on, laterSet: off, run: run},
		{name: "rule turned on after the draft", rule: off, laterSet: on, run: run, want: "🤖 AI 代答，仅供参考 · Codex · gpt-x · 1分5秒"},
		{name: "rule on with your template", rule: on, template: custom, run: run, want: "🤖 替我答的 · Codex · gpt-x · 1分5秒"},
		{name: "no rule, footer on", run: run, want: "🤖 AI 代答，仅供参考 · Codex · gpt-x · 1分5秒"},
		{name: "no rule, footer off", channelOff: true, run: run},
		{name: "a rainbow footer keeps a value on its line", color: "rainbow", run: runInfo{Agent: "Codex", Model: "gpt\nx"}, want: "🤖 AI 代答，仅供参考 · Codex · gpt x · 1分5秒"},
		{name: "unknown writer", want: "🤖 AI 代答，仅供参考"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newDraftEnv(t)
			x.h.mu.Lock()
			x.h.cat[larkxID].Contributes.Channel.NoFooter = tc.channelOff
			x.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: map[string]any{"footer_color": tc.color}}
			x.h.mu.Unlock()
			rem := &inboxReminder{Href: "#/inbox/larkx/g1", Draft: "起草的原文", Run: tc.run}
			if tc.run.Agent != "" {
				rem.Run.StartedAt = time.Now().Add(-65 * time.Second)
			}
			setRule := func(semantic map[string]any) {
				x.sp.mu.Lock()
				defer x.sp.mu.Unlock()
				x.sp.watches = []*ExtWatchRule{{ID: "w1", Kind: watchKindRule, Enabled: true, Action: watchActionSemantic, Semantic: semantic}}
			}
			if tc.rule != nil {
				setRule(tc.rule)
				rem.WatchRuleID, rem.WatchMsgKey = "w1", "larkx:g1:m1"
			}
			e, _, err := x.sp.reply(mainThread, "替你起草了一条回复", "", nil, true, rem, nil, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if tc.laterSet != nil {
				setRule(tc.laterSet)
			}
			x.sp.mu.Lock()
			x.sp.st.Settings.ExtFooter = tc.template
			x.sp.mu.Unlock()
			// Edited in the inbox, then sent from the chat.
			if rec := x.edit(fmt.Sprintf(`{"id":%q,"draft":"改过的草稿"}`, e.ID)); rec.Code != 200 {
				t.Fatalf("edit: %d %s", rec.Code, rec.Body)
			}
			if got := x.view(e.ID); got.Draft != "改过的草稿" || got.Footer != tc.want || !got.Sendable {
				t.Fatalf("view = %+v, want footer %q", got, tc.want)
			}
			if rec := x.reply(map[string]any{"id": x.conv, "text": "改过的草稿", "reminder_entry_id": e.ID, "draft_direct": true}); rec.Code != 200 {
				t.Fatalf("send: %d %s", rec.Code, rec.Body)
			}
			want := "改过的草稿"
			if tc.want != "" {
				want += "\n\n" + tc.want
			}
			if got := x.sentTexts(); len(got) != 1 || got[0] != want || strings.Contains(got[0], "AI 代发（Duomu）") {
				t.Fatalf("sent %q, want %q", got, want)
			}
			// The card keeps the footer that went out, whatever the settings become.
			x.sp.mu.Lock()
			x.sp.st.Settings.ExtFooter = "后来的尾标"
			x.sp.mu.Unlock()
			if got := x.view(e.ID).Send; got.State != draftSent || got.Footer != tc.want {
				t.Fatalf("the card holds %+v, want footer %q", got, tc.want)
			}
		})
	}
}

// sendDoc sends a document draft of text from the chat, by a page that shows reply.
func (x *draftEnv) sendDoc(id, text, reply string) (rec *httptest.ResponseRecorder) {
	var ready struct{ Ref, Proof, Text string }
	for _, action := range []string{"prepare_reply", "reply"} {
		b, err := json.Marshal(map[string]any{"id": x.conv, "comment": "second", "action": action, "text": orStr(ready.Text, reply), "ref": ready.Ref,
			"proof": ready.Proof, "draft_text": text, "draft_direct": true, "reminder_entry_id": id})
		if err != nil {
			x.t.Error(err)
		}
		rec = httptest.NewRecorder()
		x.sp.s.inboxLarkDoc(rec, httptest.NewRequest("POST", "/api/inbox/lark-doc", strings.NewReader(string(b))))
		if err := json.Unmarshal(rec.Body.Bytes(), &ready); err != nil {
			x.t.Error(err)
		}
	}
	return rec
}

// fakeDocReply is Feishu's answer to a comment it added.
func fakeDocReply(req extproto.LarkDocRequest) extproto.LarkDocResult {
	reply := extproto.LarkDocReply{ID: "reply1", Text: req.Text}
	return extproto.LarkDocResult{Status: "ok", Reply: &reply, Comments: []extproto.LarkDocComment{{ID: req.Comment, Replies: []extproto.LarkDocReply{reply}}}}
}

func TestDraftSendDocCommentOnce(t *testing.T) {
	var mu sync.Mutex
	var out []string
	var fail error
	sp, _, _, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
		if req.Action == "reply" {
			mu.Lock()
			defer mu.Unlock()
			out = append(out, req.Comment+"|"+req.Text)
			if fail != nil {
				return nil, fail
			}
			return fakeDocReply(req), nil
		}
		return fixtureSnapshot(), nil
	})
	const text = "这里我来改。"
	run := runInfo{Agent: "Codex", Model: "gpt-x", StartedAt: time.Now().Add(-65 * time.Second)}
	x := &draftEnv{t: t, sp: sp, conv: c.ID}
	draft := func() string {
		e, _, err := sp.reply(mainThread, "替你起草了一条回评", "", nil, true,
			&inboxReminder{Href: "#/inbox/larkx/" + url.QueryEscape(strings.TrimPrefix(c.ID, "larkx:")) + "/second", Draft: text, Run: run}, nil, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	send := func(id string) *httptest.ResponseRecorder { return x.sendDoc(id, text, text) }

	id := draft()
	if v := x.view(id); !v.Sendable || v.Kind != "doc" || v.Topic != "second" {
		t.Fatalf("view = %+v", v)
	}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if send(id).Code == 200 {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	want := "second|" + text + "\n\n🤖 AI 代答，仅供参考 · Codex · gpt-x · 1分5秒"
	if ok.Load() != 1 || len(out) != 1 || out[0] != want {
		t.Fatalf("%d accepted, sent %q, want once %q", ok.Load(), out, want)
	}
	if state, _ := x.state(id); state != draftSent || x.pending(id) {
		t.Fatalf("state %q, pending %v", state, x.pending(id))
	}

	// No answer came back: it may be there, so it is never sent again.
	mu.Lock()
	out, fail = nil, extproto.Errorf(extproto.ErrTimeout, "no answer")
	mu.Unlock()
	id = draft()
	first, again := send(id), send(id)
	if state, _ := x.state(id); state != draftUncertain || first.Code == 200 || again.Code != 409 || len(out) != 1 || !x.pending(id) {
		t.Fatalf("state %q, %d then %d, sent %d", state, first.Code, again.Code, len(out))
	}
}

// Sending by hand in the inbox keeps its own footer choice.
func TestDraftSentFromTheInboxKeepsItsFooterChoice(t *testing.T) {
	x := newDraftEnv(t)
	id := x.draft("#/inbox/larkx/g1", "草稿甲")
	if rec := x.reply(map[string]any{"id": x.conv, "text": "手动改的甲", "reminder_entry_id": id}); rec.Code != 200 {
		t.Fatalf("inbox send: %d %s", rec.Code, rec.Body)
	}
	if got := x.sentTexts(); len(got) != 1 || got[0] != "手动改的甲" {
		t.Fatalf("sent %q", got)
	}
	if state, draft := x.state(id); state != draftSent || draft != "手动改的甲" {
		t.Fatalf("the chat shows %q %q", state, draft)
	}
	if got := x.view(id).Send.Footer; got != "" {
		t.Fatalf("the card holds a footer that was not sent: %q", got)
	}
	id = x.draft("#/inbox/larkx/g1", "草稿乙")
	if rec := x.reply(map[string]any{"id": x.conv, "text": "草稿乙", "reminder_entry_id": id, "ai_footer": true}); rec.Code != 200 {
		t.Fatalf("inbox send: %d %s", rec.Code, rec.Body)
	}
	if got, sent := x.view(id).Send.Footer, x.sentTexts(); got == "" || sent[1] != "草稿乙\n\n"+got {
		t.Fatalf("the card holds footer %q, sent %q", got, sent[1])
	}
	// Nobody knows whether this one went out, so nothing is said of its footer.
	x.fail = extproto.ErrTimeout
	id = x.draft("#/inbox/larkx/g1", "草稿丙")
	x.reply(map[string]any{"id": x.conv, "text": "草稿丙", "reminder_entry_id": id, "ai_footer": true})
	if got := x.view(id).Send; got.State != draftUncertain || got.Footer != "" {
		t.Fatalf("after a lost answer the card holds %+v", got)
	}
}

func TestDraftEditsAndDiscards(t *testing.T) {
	x := newDraftEnv(t)
	id := x.draft("#/inbox/larkx/g1", "原稿")
	send := func(text string) *httptest.ResponseRecorder {
		return x.reply(map[string]any{"id": x.conv, "text": text, "reminder_entry_id": id, "draft_direct": true})
	}
	if rec := x.edit(fmt.Sprintf(`{"id":%q,"draft":"新稿"}`, id)); rec.Code != 200 {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	// A page still showing the old text sends nothing.
	if rec := send("原稿"); rec.Code != 409 || !strings.Contains(rec.Body.String(), draftCodeChanged) {
		t.Fatalf("stale page: %d %s", rec.Code, rec.Body)
	}
	if rec := x.edit(fmt.Sprintf(`{"id":%q,"discard":true,"text_rev":1}`, id)); rec.Code != 200 {
		t.Fatalf("discard: %d %s", rec.Code, rec.Body)
	}
	if rec := send("新稿"); rec.Code != 409 || !strings.Contains(rec.Body.String(), draftCodeMissing) {
		t.Fatalf("discarded: %d %s", rec.Code, rec.Body)
	}
	// Taken up again in the inbox, it can be sent again.
	if rec := x.edit(fmt.Sprintf(`{"id":%q,"draft":"再改","text_rev":2}`, id)); rec.Code != 200 {
		t.Fatalf("edit again: %d %s", rec.Code, rec.Body)
	}
	if rec := send("再改"); rec.Code != 200 {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	if rec := x.edit(fmt.Sprintf(`{"id":%q,"draft":"发完再改"}`, id)); rec.Code != 409 {
		t.Fatalf("edit after sending: %d %s", rec.Code, rec.Body)
	}
	if n := len(x.sentTexts()); n != 1 {
		t.Fatalf("sent %d times", n)
	}
}

func TestDraftHintsAfterItWasWritten(t *testing.T) {
	x := newDraftEnv(t)
	id := x.draft("#/inbox/larkx/g1", "草稿")
	if v := x.view(id); v.Newer || v.Replied || v.Name != "发布值班群" || v.Conv != "larkx:g1" {
		t.Fatalf("fresh draft: %+v", v)
	}
	later := time.Now().Add(time.Minute)
	x.h.store.noteLatest(x.conv, later, inboxPreview("还有别的问题", "同事甲", false))
	if v := x.view(id); !v.Newer || v.Replied || !v.Sendable {
		t.Fatalf("after their message: %+v", v)
	}
	x.h.store.noteLatest(x.conv, later.Add(time.Minute), inboxPreview("我自己回了", "", true))
	if v := x.view(id); v.Newer || !v.Replied || !v.Sendable {
		t.Fatalf("after your own reply: %+v", v)
	}
	// A page that did not show it yet is stopped once, then sends.
	press := map[string]any{"id": x.conv, "text": "草稿", "reminder_entry_id": id, "draft_direct": true}
	if rec := x.reply(press); rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_replied") || len(x.sentTexts()) != 0 {
		t.Fatalf("unseen reply: %d %s", rec.Code, rec.Body)
	}
	press["draft_replied_seen"] = true
	if rec := x.reply(press); rec.Code != 200 || len(x.sentTexts()) != 1 {
		t.Fatalf("seen reply: %d %s", rec.Code, rec.Body)
	}
	// A channel that cannot send offers no button.
	unknown := x.draft("#/inbox/lark-bot/c1", "草稿")
	if v := x.view(unknown); v.Sendable {
		t.Fatalf("unknown channel: %+v", v)
	}
}

// A hub stopped in the middle of a send does not know how it ended, whatever an
// earlier try or the outbox says.
func TestDraftClaimAfterRestart(t *testing.T) {
	x := newDraftEnv(t)
	for _, href := range []string{"#/inbox/larkx/g1", "#/inbox/github/owner%2Frepo%2342"} {
		id := x.draft(href, "草稿")
		x.fail = extproto.ErrCannotSend
		if strings.Contains(href, larkxID) {
			x.press(id, "草稿") // refused, so it may be claimed again
		}
		x.fail = ""
		ref := x.claim(id, "草稿")
		if v := x.view(id); v.Send.State != draftSending {
			t.Fatalf("while sending: %+v", v.Send)
		}
		if err := x.h.store.putOut(&OutboxItem{Ref: ref, Conv: x.conv, Kind: extproto.KindAnswer, Text: "草稿",
			State: outPending, At: time.Now(), ReminderEntry: id}); err != nil {
			t.Fatal(err)
		}
		sent := len(x.refs())
		x.sp.mu.Lock()
		x.sp.draftSends = nil // a new process knows of no request
		x.sp.mu.Unlock()
		if v := x.view(id); v.Send.State != draftUncertain {
			t.Fatalf("%s: %+v, want uncertain", href, v.Send)
		}
		x.h.retryPendingSends(x.h.run(larkxID))
		if rec := x.press(id, "草稿"); rec.Code != 409 || len(x.refs()) != sent {
			t.Fatalf("again: %d %s, sent %d more", rec.Code, rec.Body, len(x.refs())-sent)
		}
		if o := x.h.store.out(ref); o == nil || o.State != extproto.DeliveryUncertain {
			t.Fatalf("queued send = %+v, want uncertain", o)
		}
	}
}

// Only a send Feishu refused can be sent again, and each send is its own.
func TestDraftSendOutcomes(t *testing.T) {
	for _, tc := range []struct {
		code, state string
		again       int
	}{
		{extproto.ErrCannotSend, draftFailed, 200},
		{extproto.ErrNotSignedIn, draftFailed, 200},
		{extproto.ErrNotReady, draftFailed, 200},
		{extproto.ErrUncertain, draftUncertain, 409},
		{extproto.ErrTimeout, draftUncertain, 409},
		{extproto.ErrInternal, draftUncertain, 409},
		{fakeEmptyReceipt, draftUncertain, 409},
	} {
		t.Run(tc.code, func(t *testing.T) {
			x := newDraftEnv(t)
			id := x.draft("#/inbox/larkx/g1", "草稿")
			x.fail = tc.code
			x.press(id, "草稿")
			if v := x.view(id); v.Send.State != tc.state || !x.pending(id) {
				t.Fatalf("after %s: %+v", tc.code, v.Send)
			}
			x.h.retryPendingSends(x.h.run(larkxID))
			if n := len(x.refs()); n != 1 {
				t.Fatalf("sent %d times by itself", n)
			}
			x.mu.Lock()
			x.fail = ""
			x.mu.Unlock()
			if rec := x.press(id, "草稿"); rec.Code != tc.again {
				t.Fatalf("again: %d %s", rec.Code, rec.Body)
			}
			if tc.again == 200 {
				refs := x.refs()
				if state, _ := x.state(id); state != draftSent || len(refs) != 2 || refs[0] == refs[1] {
					t.Fatalf("state %q, refs %q", state, refs)
				}
				x.sp.settleDraftSend(id, refs[0], draftSend{State: draftFailed, Error: "late"}) // the first send's receipt
				if state, _ := x.state(id); state != draftSent {
					t.Fatalf("an old receipt made it %q", state)
				}
			}
		})
	}
}

// Router, workers and paired computers reach the hub through agent routes; none
// of the ways to send or edit a draft is one, so authorizeRequest refuses them.
func TestDraftSendIsForTheOwnersPagesOnly(t *testing.T) {
	for _, path := range []string{"/api/inbox/reply", "/api/inbox/reminder", "/api/inbox/channel/github/comment", "/api/inbox/lark-doc"} {
		if isSuperOrExtActionRoute(httptest.NewRequest("POST", path, nil)) {
			t.Errorf("%s is open to agents", path)
		}
	}
}

// A connector ties a ref to its text, so a refused draft that was emptied and
// written again needs a ref of its own.
func TestDraftWrittenAgainAfterARefusalIsANewSend(t *testing.T) {
	texts := map[string]string{} // as the connector remembers them
	refuse := true
	sp, h, _, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
		if req.Action != "reply" {
			return fixtureSnapshot(), nil
		}
		if text, known := texts[req.Ref]; known && text != req.Text {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "操作目标已变更")
		} else if known {
			return nil, extproto.Errorf(extproto.ErrUncertain, "这条回复可能已经发出，请到飞书确认")
		}
		texts[req.Ref] = req.Text
		if refuse {
			return nil, extproto.Errorf("rejected", "飞书拒绝了这条回复")
		}
		return fakeDocReply(req), nil
	})
	x := &draftEnv{t: t, sp: sp, h: h, conv: c.ID}
	for _, again := range []string{"原稿", "改过的稿"} {
		id := x.draft("#/inbox/larkx/"+url.QueryEscape(strings.TrimPrefix(c.ID, "larkx:"))+"/second", "原稿")
		refuse = true
		x.sendDoc(id, "原稿", "原稿")
		if state, _ := x.state(id); state != draftFailed {
			t.Fatalf("refused: state %q", state)
		}
		for rev, change := range []string{`"discard":true`, fmt.Sprintf(`"draft":%q`, again)} {
			if rec := x.edit(fmt.Sprintf(`{"id":%q,%s,"text_rev":%d}`, id, change, rev)); rec.Code != 200 {
				t.Fatalf("%s: %d %s", change, rec.Code, rec.Body)
			}
		}
		refuse = false
		rec := x.sendDoc(id, again, again)
		if state, _ := x.state(id); rec.Code != 200 || state != draftSent {
			t.Fatalf("%s: %d %s, state %q", again, rec.Code, rec.Body, state)
		}
	}
}
