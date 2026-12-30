package duomu

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// oldDraft is a draft as hubs wrote it before the chat could send one.
func (x *draftEnv) oldDraft(href, text string) string {
	x.t.Helper()
	return x.write(&inboxReminder{Href: href, Draft: text})
}

func (x *draftEnv) write(rem *inboxReminder) string {
	x.t.Helper()
	e, _, err := x.sp.reply(mainThread, "替你起草了一条回复", "", nil, true, rem, nil, "", "", "")
	if err != nil {
		x.t.Fatal(err)
	}
	return e.ID
}

// Nothing recorded whether an old draft went out, so the chat never sends one.
func TestDraftWrittenBeforeDirectSendStaysInTheInbox(t *testing.T) {
	const text = "收到，今晚我来盯。"
	for name, since := range map[string]func(x *draftEnv, id string) (now string, textRev int){
		"sent from the inbox": func(x *draftEnv, _ string) (string, int) {
			x.reply(map[string]any{"id": x.conv, "text": text}) // an old hub left the draft as it was
			return text, 0
		},
		"answered in Feishu": func(x *draftEnv, _ string) (string, int) {
			x.h.store.noteLatest(x.conv, time.Now().Add(time.Minute), inboxPreview("我自己回了", "", true))
			return text, 0
		},
		"not sent": func(*draftEnv, string) (string, int) { return text, 0 },
		"edited, then sent": func(x *draftEnv, id string) (string, int) {
			const edited = "收到，今晚换我来盯。"
			if rec := x.edit(fmt.Sprintf(`{"id":%q,"draft":%q}`, id, edited)); rec.Code != 200 {
				t.Fatalf("edit: %d %s", rec.Code, rec.Body)
			}
			x.reply(map[string]any{"id": x.conv, "text": edited})
			return edited, 1
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newDraftEnv(t)
			id := x.oldDraft("#/inbox/larkx/g1", text)
			now, rev := since(x, id)
			before := len(x.sentTexts())
			if v := x.view(id); v.Sendable || v.Draft != now {
				t.Errorf("view = %+v, want the draft without a button", v)
			}
			for _, seen := range []bool{false, true} {
				rec := x.reply(map[string]any{"id": x.conv, "text": now, "reminder_entry_id": id, "draft_direct": true, "draft_replied_seen": seen})
				if rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_manual") {
					t.Errorf("direct send, answer seen %v: %d %s", seen, rec.Code, rec.Body)
				}
			}
			if n := len(x.sentTexts()) - before; n != 0 {
				t.Errorf("sent %d times", n)
			}
			// Sending it by hand in the inbox works as ever.
			if rec := x.reply(map[string]any{"id": x.conv, "text": now, "reminder_entry_id": id, "draft_text_rev": rev}); rec.Code != 200 || len(x.sentTexts()) != before+1 {
				t.Errorf("by hand: %d %s", rec.Code, rec.Body)
			}
		})
	}
	t.Run("GitHub", func(t *testing.T) {
		x := newDraftEnv(t)
		g := x.attachGitHub()
		id := x.oldDraft(pullRequest, "Thanks!")
		if x.view(id).Sendable {
			t.Error("the page offers to send it")
		}
		if rec := x.comment(id, "Thanks!", true); rec.Code != 409 || g.posted["Thanks!"] != 0 {
			t.Errorf("comment: %d %s, posted %d times", rec.Code, rec.Body, g.posted["Thanks!"])
		}
	})
	t.Run("document", func(t *testing.T) {
		var out []string
		sp, _, _, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
			if req.Action == "reply" {
				out = append(out, req.Text)
				return fakeDocReply(req), nil
			}
			return fixtureSnapshot(), nil
		})
		x := &draftEnv{t: t, sp: sp, conv: c.ID}
		id := x.oldDraft("#/inbox/larkx/"+url.QueryEscape(strings.TrimPrefix(c.ID, "larkx:"))+"/second", text)
		if x.view(id).Sendable {
			t.Error("the page offers to send it")
		}
		if rec := x.sendDoc(id, text, text); rec.Code != 409 || len(out) != 0 {
			t.Errorf("comment: %d %s, sent %q", rec.Code, rec.Body, out)
		}
	})
}

// A draft an agent writes now can be sent from the chat, once.
func TestDraftWrittenNowIsSentFromTheChatOnce(t *testing.T) {
	x := newDraftEnv(t)
	const text = "收到，今晚我来盯。"
	rec := httptest.NewRecorder()
	x.sp.s.superReply(rec, httptest.NewRequest("POST", "/api/super/reply", strings.NewReader(
		fmt.Sprintf(`{"text":"替你起草了一条回复","check":true,"inbox":"#/inbox/larkx/g1","draft":%q}`, text))))
	var wrote struct{ Entry string }
	if err := json.Unmarshal(rec.Body.Bytes(), &wrote); err != nil || wrote.Entry == "" {
		t.Fatalf("reply: %d %s", rec.Code, rec.Body)
	}
	id := wrote.Entry
	if !x.view(id).Sendable {
		t.Fatal("a new draft has no button")
	}
	first, again := x.press(id, text), x.press(id, text)
	if first.Code != 200 || again.Code != 409 || x.sentCount(text) != 1 {
		t.Fatalf("%d then %d, sent %q", first.Code, again.Code, x.sentTexts())
	}
}
