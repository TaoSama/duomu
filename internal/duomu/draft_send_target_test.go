package duomu

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func (x *draftEnv) editRev(id, change string, rev int) (*httptest.ResponseRecorder, int) {
	x.t.Helper()
	rec := x.edit(fmt.Sprintf(`{"id":%q,%s,"text_rev":%d}`, id, change, rev))
	var res struct {
		TextRev int `json:"text_rev"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		x.t.Fatal(err)
	}
	return rec, res.TextRev
}

// Two devices edit the same text; the one that arrives late changes nothing.
func TestDraftLateEditDoesNotReplaceANewerOne(t *testing.T) {
	x := newDraftEnv(t)
	id := x.draft("#/inbox/larkx/g1", "原稿")
	rec, rev := x.editRev(id, `"draft":"新稿"`, 0)
	if rec.Code != 200 || rev != 1 {
		t.Fatalf("first edit: %d %s", rec.Code, rec.Body)
	}
	for _, late := range []string{`"draft":"旧页面的修改"`, `"discard":true`} {
		rec, rev = x.editRev(id, late, 0)
		if rec.Code != 409 || rev != 1 || !strings.Contains(rec.Body.String(), draftCodeChanged) || !strings.Contains(rec.Body.String(), "新稿") {
			t.Fatalf("late %s: %d %s", late, rec.Code, rec.Body)
		}
	}
	if state, draft := x.state(id); state != "" || draft != "新稿" {
		t.Fatalf("after late edits: %q %q", state, draft)
	}
	// Saving the same text again, after a lost answer, is no conflict.
	if rec, rev = x.editRev(id, `"draft":"新稿"`, 0); rec.Code != 200 || rev != 1 {
		t.Fatalf("repeated edit: %d %s", rec.Code, rec.Body)
	}
	if rec := x.press(id, "旧页面的修改"); rec.Code != 409 || len(x.refs()) != 0 {
		t.Fatalf("the old text was sent: %d %s", rec.Code, rec.Body)
	}
	// A send that failed is no change of the text: the open editor goes on.
	x.fail = extproto.ErrCannotSend
	x.press(id, "新稿")
	if rec, rev = x.editRev(id, `"draft":"更新的稿"`, 1); rec.Code != 200 || rev != 2 {
		t.Fatalf("edit after a failed send: %d %s", rec.Code, rec.Body)
	}
}

// The chat's button sends only to the conversation and message the draft names.
func TestDraftGoesOnlyWhereItSays(t *testing.T) {
	x := newDraftEnv(t)
	x.roots = map[string]string{"3003": "3001"}
	m := x.h.manifest(larkxID)
	file := func(chat, id string) {
		if _, _, err := x.h.fileIncoming(m, incomingMsg{Chat: chat, ChatName: chat, ChatKind: chatGroup, ID: id,
			Sender: "u1", SenderName: "同事甲", Text: "消息 " + id, At: time.Now().Add(-time.Minute), Live: true}); err != nil {
			t.Fatal(err)
		}
	}
	file("g1", "3001")
	file("g1", "3002")
	file("g1", "3003")
	file("g2", "4001")
	for _, tc := range []struct {
		name, href, conv, reply, mode string
		inbox, ok                     bool
	}{
		{name: "another group", href: "g1/3001", conv: "g2", reply: "4001", mode: "quote"},
		{name: "another group from the inbox", href: "g1/3001", conv: "g2", reply: "4001", mode: "quote", inbox: true},
		{name: "another message", href: "g1/3001", conv: "g1", reply: "3002", mode: "quote"},
		{name: "no message", href: "g1/3001", conv: "g1"},
		{name: "a message the draft does not name", href: "g1", conv: "g1", reply: "3001", mode: "quote"},
		{name: "the message", href: "g1/3001", conv: "g1", reply: "3001", mode: "quote", ok: true},
		{name: "the topic the message is in", href: "g1/3003", conv: "g1", reply: "3001", mode: "comment", ok: true},
		{name: "the topic as a quote", href: "g1/3003", conv: "g1", reply: "3001", mode: "quote"},
		{name: "the message as a new topic", href: "g1/3001", conv: "g1", reply: "3001", mode: "create_topic"},
		{name: "another topic", href: "g1/3003", conv: "g1", reply: "3002", mode: "comment"},
		{name: "the group", href: "g1", conv: "g1", ok: true},
		{name: "another message picked in the inbox", href: "g1/3001", conv: "g1", reply: "3002", mode: "quote", inbox: true, ok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, before := x.draft("#/inbox/larkx/"+tc.href, "草稿"), len(x.refs())
			body := map[string]any{"id": convID(larkxID, tc.conv), "text": "草稿", "reminder_entry_id": id, "draft_replied_seen": true}
			if tc.reply != "" {
				body["reply_to"], body["reply_mode"] = tc.reply, tc.mode
			}
			if !tc.inbox {
				body["draft_direct"] = true
			}
			rec := x.reply(body)
			sent := len(x.refs()) - before
			state, _ := x.state(id)
			if tc.ok && (rec.Code != 200 || sent != 1 || state != draftSent) {
				t.Fatalf("%d %s, sent %d, state %q", rec.Code, rec.Body, sent, state)
			}
			if !tc.ok && (rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_target") || sent != 0 || state != "") {
				t.Fatalf("%d %s, sent %d, state %q", rec.Code, rec.Body, sent, state)
			}
		})
	}
}

// A draft for one channel is not sent by another, from any page.
func TestDraftStaysInItsChannel(t *testing.T) {
	x := newDraftEnv(t)
	x.attachGitHub()
	for _, direct := range []bool{true, false} {
		id := x.draft(pullRequest, "草稿")
		if rec := x.reply(map[string]any{"id": x.conv, "text": "草稿", "reminder_entry_id": id, "draft_direct": direct}); rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_target") {
			t.Fatalf("GitHub draft to Feishu: %d %s", rec.Code, rec.Body)
		}
	}
	if rec := x.comment(x.draft("#/inbox/larkx/g1", "草稿"), "草稿", true); rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_target") {
		t.Fatalf("Feishu draft to GitHub: %d %s", rec.Code, rec.Body)
	}
	if len(x.refs()) != 0 {
		t.Fatalf("sent %q", x.refs())
	}
}

// An inbox page left open on an older text cannot send it.
func TestDraftOldInboxPageSendsNothing(t *testing.T) {
	x := newDraftEnv(t)
	send := func(id, text string, rev int) *httptest.ResponseRecorder {
		return x.reply(map[string]any{"id": x.conv, "text": text, "reminder_entry_id": id, "draft_text_rev": rev})
	}
	for _, change := range []string{`"draft":"新稿"`, `"discard":true`} {
		id := x.draft("#/inbox/larkx/g1", "原稿")
		_, rev := x.editRev(id, change, 0)
		if rec := send(id, "原稿", 0); rec.Code != 409 || !strings.Contains(rec.Body.String(), draftCodeChanged) || !strings.Contains(rec.Body.String(), "刷新") {
			t.Fatalf("after %s: %d %s", change, rec.Code, rec.Body)
		}
		if rec := send(id, "新稿", rev); (rec.Code == 200) != (rev == 1 && change == `"draft":"新稿"`) {
			t.Fatalf("the current page after %s: %d %s", change, rec.Code, rec.Body)
		}
	}
	if got := x.sentTexts(); len(got) != 1 || !strings.HasPrefix(got[0], "新稿") {
		t.Fatalf("sent %q", got)
	}
}

// You answered in the topic; the hub may have stored that, or only Feishu shows it.
func TestDraftSeesYourAnswerInTheTopic(t *testing.T) {
	yes := true
	for _, stored := range []bool{true, false} {
		x := newDraftEnv(t)
		x.roots = map[string]string{"comment1": "root1"}
		id := x.draft("#/inbox/larkx/g1/comment1", "草稿")
		at := time.Now().Add(time.Second)
		if stored {
			if _, _, err := x.h.fileIncoming(x.h.manifest(larkxID), incomingMsg{Chat: "g1", ChatName: "g1", ChatKind: chatGroup, ID: "mine", Sender: "me", SenderName: "我",
				Mine: true, Owner: true, Live: true, Text: "我已回", At: at, RootID: "root1", Topic: "root1", LarkMessage: extproto.LarkMessage{RootID: "root1", ThreadID: "t1"}}); err != nil {
				t.Fatal(err)
			}
		} else {
			x.topic = []extproto.Message{{ID: "mine", At: at.Format(time.RFC3339), Owner: &yes}}
		}
		body := map[string]any{"id": x.conv, "text": "草稿", "reminder_entry_id": id, "draft_direct": true, "reply_to": "root1", "reply_mode": "comment"}
		if rec := x.reply(body); rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_replied") || len(x.refs()) != 0 {
			t.Fatalf("stored %v: %d %s", stored, rec.Code, rec.Body)
		}
		if v := x.view(id); !v.Replied {
			t.Fatalf("stored %v: the page does not say so: %+v", stored, v)
		}
		body["draft_replied_seen"] = true
		if rec := x.reply(body); rec.Code != 200 {
			t.Fatalf("stored %v, pressed again: %d %s", stored, rec.Code, rec.Body)
		}
	}
}

// The page looked the message up while it was a plain one. As a topic it is
// answered another way, and you may have answered in it.
func TestDraftMessageThatBecameATopic(t *testing.T) {
	x := newDraftEnv(t)
	id := x.draft("#/inbox/larkx/g1/m1", "草稿")
	yes := true
	x.threads = map[string]string{"m1": "t1"}
	x.topic = []extproto.Message{{ID: "mine", At: time.Now().Add(time.Second).Format(time.RFC3339), Owner: &yes}}
	press := func(mode string) *httptest.ResponseRecorder {
		return x.reply(map[string]any{"id": x.conv, "text": "草稿", "reminder_entry_id": id, "draft_direct": true, "reply_to": "m1", "reply_mode": mode})
	}
	if rec := press("quote"); rec.Code != 409 || !strings.Contains(rec.Body.String(), draftCodeTarget) || !strings.Contains(rec.Body.String(), "刷新") {
		t.Fatalf("quote: %d %s", rec.Code, rec.Body)
	}
	if rec := press("comment"); rec.Code != 409 || !strings.Contains(rec.Body.String(), draftCodeReplied) {
		t.Fatalf("comment: %d %s", rec.Code, rec.Body)
	}
	if state, _ := x.state(id); state != "" || len(x.refs()) != 0 {
		t.Fatalf("state %q, sent %q", state, x.refs())
	}
}
