package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

const testBadgeApp = "cli_example"

func (sp *Super) setBadgeApp(app string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.st.Settings.ExtBadgeApp = app
}

func TestBadgeIsOnlyForWhatYouConfirmed(t *testing.T) {
	image, file := OutFile{Mime: "image/png"}, OutFile{Mime: "application/pdf"}
	for name, tc := range map[string]struct {
		seen sendSeen
		want bool
	}{
		"nothing known":        {sendSeen{}, false},
		"not shown whole":      {(&OutboxItem{}).seen(false), false},
		"typed or draft":       {(&OutboxItem{Seen: true}).seen(false), true},
		"with a picture":       {(&OutboxItem{Seen: true, Files: []OutFile{image}}).seen(false), true},
		"with a file":          {(&OutboxItem{Seen: true, Files: []OutFile{image, file}}).seen(false), false},
		"picture as a link":    {(&OutboxItem{Seen: true, Files: []OutFile{{Mime: "image/png", Link: "l"}}}).seen(false), false},
		"links added to it":    {(&OutboxItem{Seen: true, Files: []OutFile{image}}).seen(true), false},
		"confirmed":            {ownerConfirm{Action: "send_message", Named: true, Chats: 1}.seen(), true},
		"confirmed for many":   {ownerConfirm{Action: "send_message", Named: true, Chats: 2}.seen(), false},
		"chat shown by id":     {ownerConfirm{Action: "send_message", Chats: 1}.seen(), false},
		"kept by an older hub": {ownerConfirm{Action: "send_message"}.seen(), false},
		"pictures by path":     {ownerConfirm{Action: "send_images", Named: true, Chats: 1}.seen(), false},
		"files by path":        {ownerConfirm{Action: "send_files", Named: true, Chats: 1}.seen(), false},
		"not confirmed at all": {ownerConfirm{}.seen(), false},
	} {
		if got := tc.seen.noBadge() == ""; got != tc.want {
			t.Errorf("%s: badge %v, %q", name, got, tc.seen.noBadge())
		}
	}
}

func (x *draftEnv) lastSend() (extproto.Send, *OutboxItem) {
	x.t.Helper()
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.out) == 0 {
		x.t.Fatal("nothing was sent")
	}
	send := x.out[len(x.out)-1]
	return send, x.h.store.out(send.Ref)
}

func TestBadgeFollowsWhatThePageShowed(t *testing.T) {
	x := newDraftEnv(t)
	type want struct {
		app, why string
	}
	check := func(name string, w want) {
		t.Helper()
		send, o := x.lastSend()
		if send.BadgeApp != w.app || o.NoBadge != w.why {
			t.Errorf("%s: sent through %q, noted %q", name, send.BadgeApp, o.NoBadge)
		}
	}
	const unseen = "没有经你逐条确认"
	for _, on := range []bool{false, true} {
		app, why := "", ""
		if on {
			app, why = testBadgeApp, unseen
		}
		x.sp.setBadgeApp(app)
		x.reply(map[string]any{"id": x.conv, "text": "自己打的字", "seen": true})
		check("typed", want{app, ""})
		x.reply(map[string]any{"id": x.conv, "text": "旧页面发的"})
		check("a page that does not say", want{"", why})
		for _, whole := range []bool{true, false} {
			id := x.draft("#/inbox/larkx/g1", "草稿")
			rec := x.reply(map[string]any{"id": x.conv, "text": "草稿", "reminder_entry_id": id, "draft_direct": true, "seen": whole})
			if rec.Code != http.StatusOK {
				t.Fatalf("draft: %d %s", rec.Code, rec.Body)
			}
			if whole {
				check("draft in full", want{app, ""})
			} else {
				check("draft cut short", want{"", why})
			}
		}
	}
}

// Everything the hub sends by itself goes through sendOut, whatever its kind.
func TestBadgeNeverOnAutomaticMessages(t *testing.T) {
	x := newDraftEnv(t)
	x.sp.setBadgeApp(testBadgeApp)
	for _, kind := range []string{extproto.KindAnswer, extproto.KindProgress, extproto.KindResult, extproto.KindPush} {
		if _, err := x.h.sendOut(extThreadPrefix+x.conv, "自动发的 "+kind, kind, runInfo{}, ""); err != nil {
			t.Fatal(err)
		}
		waitFor(t, kind+" sent", func() bool { return x.sentCount("自动发的 "+kind) == 1 })
		if send, _ := x.lastSend(); send.BadgeApp != "" {
			t.Errorf("%s went out through %q", kind, send.BadgeApp)
		}
	}
	// A rule's automatic answer is stored like a page's reply, and says nothing of being seen.
	c, _ := x.h.store.conv(x.conv)
	if _, err := x.h.sendInboxReplyWithWatch(c, "规则自动回复", true, runInfo{}, nil, "", "", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if send, o := x.lastSend(); send.BadgeApp != "" || o.NoBadge == "" {
		t.Errorf("a rule's reply went out through %q, noted %q", send.BadgeApp, o.NoBadge)
	}
}

func TestBadgeRefusalAndDoubtKeepToOneChannel(t *testing.T) {
	x := newDraftEnv(t)
	x.sp.setBadgeApp(testBadgeApp)
	for _, tc := range []struct{ code, state string }{{extproto.ErrCannotSend, draftFailed}, {extproto.ErrUncertain, draftUncertain}} {
		text := "草稿 " + tc.code
		id := x.draft("#/inbox/larkx/g1", text)
		body := map[string]any{"id": x.conv, "text": text, "reminder_entry_id": id, "draft_direct": true, "draft_replied_seen": true, "seen": true}
		x.mu.Lock()
		x.fail = tc.code
		x.mu.Unlock()
		x.reply(body)
		if state, draft := x.state(id); state != tc.state || draft != text || x.sentCount(text) != 1 {
			t.Fatalf("%s: state %q, draft %q, sent %d times", tc.code, state, draft, x.sentCount(text))
		}
		x.mu.Lock()
		x.fail = ""
		x.mu.Unlock()
		x.reply(body) // the button again
		want := 2
		if tc.state == draftUncertain {
			want = 1
		}
		if got := x.sentCount(text); got != want {
			t.Errorf("%s: sent %d times, want %d", tc.code, got, want)
		}
	}
}

func TestBadgeOnConfirmedCalls(t *testing.T) {
	to := func(chat, text string) directCall {
		return directCall{"send_message", map[string]any{"chat": chat, "text": text}}
	}
	for name, tc := range map[string]struct {
		calls []directCall
		want  string
	}{
		"one":              {[]directCall{to("elsewhere", "一")}, testBadgeApp},
		"two to one chat":  {[]directCall{to("elsewhere", "一"), to("elsewhere", "二")}, testBadgeApp},
		"to several chats": {[]directCall{to("elsewhere", "一"), to("group", "一")}, ""},
		"a file":           {[]directCall{{"send_files", map[string]any{"chat": "elsewhere", "paths": "/tmp/a.pdf"}}}, ""},
		"a picture":        {[]directCall{{"send_images", map[string]any{"chat": "elsewhere", "paths": "/tmp/a.png"}}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDirectConfirm(t)
			d.sp.setBadgeApp(testBadgeApp)
			d.asks("/ai 发给elsewhere群", tc.calls...)
			d.arrives("/ai 确认")
			d.waitReply()
			d.mu.Lock()
			defer d.mu.Unlock()
			if len(d.calls) != len(tc.calls) {
				t.Fatalf("ran %+v", d.calls)
			}
			for _, c := range d.calls {
				if c.BadgeApp != tc.want {
					t.Errorf("%s went out through %q, want %q", c.Name, c.BadgeApp, tc.want)
				}
			}
			for _, r := range d.replies { // the outcome told in the chat is not yours to confirm
				if r.BadgeApp != "" {
					t.Errorf("the receipt went out through %q", r.BadgeApp)
				}
			}
		})
	}
}

func TestNoBadgeOnWhatRunsAtOnce(t *testing.T) {
	d := newDirectConfirm(t)
	d.sp.setBadgeApp(testBadgeApp)
	asked := d.says(true, "/ai 发给elsewhere群：你好")
	if rec := d.do(assistantFor(asked), "send_message", map[string]any{"chat": "elsewhere", "text": "你好"}); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.calls) != 1 || d.calls[0].BadgeApp != "" {
		t.Fatalf("sent %+v", d.calls)
	}
}

func TestBadgeSettingNeedsAnAppThatWorks(t *testing.T) {
	status := extproto.BadgeStatus{Bots: []extproto.BadgeBot{{App: "cli_ok", Name: "示例机器人"}, {App: "cli_expired", Name: "过期的", Code: "expired"}}}
	asked := 0
	var fails error
	sp, _, _, _, _ := newContextAPITestEnv(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MBadgeStatus {
			asked++
			return status, fails
		}
		return struct{}{}, nil
	})
	save := func(body string) (int, string) {
		rec := httptest.NewRecorder()
		sp.s.extSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/ext/settings", strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	saved := func() string {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return sp.st.Settings.ExtBadgeApp + " " + sp.st.Settings.ExtBadgeName
	}
	for _, app := range []string{"cli_expired", "cli_unknown"} {
		if code, _ := save(`{"badge_app":"` + app + `","footer":"不该存"}`); code != http.StatusConflict || saved() != " " || sp.settings().ExtFooter != "" {
			t.Fatalf("%s: %d, saved %q", app, code, saved())
		}
	}
	if code, body := save(`{"badge_app":"cli_ok"}`); code != http.StatusOK || saved() != "cli_ok 示例机器人" || !strings.Contains(body, `"badge_app":"cli_ok"`) {
		t.Fatalf("%d %s", code, body)
	}
	// Saving other settings later must not depend on it.
	asked, fails = 0, extproto.Errorf(extproto.ErrInternal, "down")
	if code, _ := save(`{"badge_app":"cli_ok","footer":"新尾标"}`); code != http.StatusOK || asked != 0 || saved() != "cli_ok 示例机器人" {
		t.Fatalf("unchanged: %d, asked %d times, saved %q", code, asked, saved())
	}
	if code, _ := save(`{"footer":"x"}`); code != http.StatusOK || saved() != "cli_ok 示例机器人" {
		t.Fatalf("left out: %d, saved %q", code, saved())
	}
	if code, _ := save(`{"badge_app":""}`); code != http.StatusOK || saved() != " " {
		t.Fatalf("off: %d, saved %q", code, saved())
	}
	rec := httptest.NewRecorder()
	sp.s.extBadge(rec, httptest.NewRequest(http.MethodGet, "/api/ext/badge", nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "down") {
		t.Fatalf("status that failed: %d %s", rec.Code, rec.Body)
	}
}
