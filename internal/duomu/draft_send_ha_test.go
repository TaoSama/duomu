package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// snapshot copies the database, as a standby receives it; the returned function
// turns the hub into one that took over with that copy when this one was lost.
func (x *draftEnv) snapshot() (takeOver func()) {
	x.t.Helper()
	path := filepath.Join(x.t.TempDir(), "standby.db")
	x.sp.flush()
	if _, err := x.sp.db.Exec(`VACUUM INTO ?`, path); err != nil {
		x.t.Fatal(err)
	}
	return func() {
		x.t.Helper()
		db, err := openDB(path)
		if err != nil {
			x.t.Fatal(err)
		}
		x.t.Cleanup(func() { db.Close() })
		st, err := loadState(db)
		if err != nil {
			x.t.Fatal(err)
		}
		x.sp.mu.Lock()
		x.sp.db, x.h.store.db, x.sp.st, x.sp.draftSends = db, db, st, nil
		x.sp.mu.Unlock()
		convs := map[string]*InboxConv{}
		if err := loadRows(db, `SELECT data FROM ext_convs`, func(c *InboxConv) { convs[c.ID] = c }); err != nil {
			x.t.Fatal(err)
		}
		x.h.store.mu.Lock()
		x.h.store.convs = convs
		x.h.store.mu.Unlock()
		if err := x.sp.doubtUnsentDrafts(); err != nil {
			x.t.Fatal(err)
		}
	}
}

func (x *draftEnv) press(id, text string) *httptest.ResponseRecorder {
	return x.reply(map[string]any{"id": x.conv, "text": text, "reminder_entry_id": id, "draft_direct": true})
}

func (x *draftEnv) refs() (refs []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, send := range x.out {
		refs = append(refs, send.Ref)
	}
	return refs
}

// Your answer still counts when they write again after it.
func TestDraftRememberYouRepliedBeforeTheirNextMessage(t *testing.T) {
	for _, href := range []string{"#/inbox/larkx/g1", "#/inbox/larkx/g1/m1"} {
		t.Run(href, func(t *testing.T) {
			x := newDraftEnv(t)
			id := x.draft(href, "草稿")
			for i, in := range []incomingMsg{{ID: "m2", Sender: "me", SenderName: "我", Mine: true, Owner: true, Text: "我自己回了"},
				{ID: "m3", Sender: "u1", SenderName: "同事甲", Text: "还有个问题"}} {
				in.Chat, in.ChatName, in.ChatKind, in.Live = "g1", "发布值班群", chatGroup, true
				in.At = time.Now().Add(time.Duration(i+1) * time.Second)
				if _, _, err := x.h.fileIncoming(x.h.manifest(larkxID), in); err != nil {
					t.Fatal(err)
				}
			}
			if v := x.view(id); !v.Replied || !v.Newer {
				t.Fatalf("view = %+v, want replied and newer", v)
			}
			body := map[string]any{"id": x.conv, "text": "草稿", "reminder_entry_id": id, "draft_direct": true}
			if strings.HasSuffix(href, "/m1") {
				body["reply_to"], body["reply_mode"] = "m1", "quote"
			}
			if rec := x.reply(body); rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_replied") {
				t.Fatalf("press: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// The hub that was lost may have sent anything its copy still shows as unsent.
func TestDraftsAreNotSentAfterALostHub(t *testing.T) {
	x := newDraftEnv(t)
	const href = "#/inbox/larkx/g1"
	fresh, claimed, refused := x.draft(href, "草稿"), x.draft(href, "草稿"), x.draft(href, "草稿")
	dropped, done := x.draft(href, "草稿"), x.draft(href, "草稿")
	x.fail = extproto.ErrCannotSend
	x.press(refused, "草稿")
	x.fail = ""
	x.edit(fmt.Sprintf(`{"id":%q,"discard":true}`, dropped))
	again := func(id, text string) *httptest.ResponseRecorder {
		return x.reply(map[string]any{"id": x.conv, "text": text, "reminder_entry_id": id, "draft_direct": true, "draft_replied_seen": true})
	}
	if rec := again(done, "草稿"); rec.Code != 200 {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	x.claim(claimed, "草稿")
	takeOver := x.snapshot()
	if rec := again(fresh, "草稿"); rec.Code != 200 {
		t.Fatalf("send after the copy: %d %s", rec.Code, rec.Body)
	}
	sent := len(x.refs())
	takeOver()
	for _, id := range []string{fresh, claimed, refused, dropped} {
		if v := x.view(id); v.Send.State != draftUncertain {
			t.Errorf("after the takeover: %+v, want uncertain", v.Send)
		}
		if rec := x.edit(fmt.Sprintf(`{"id":%q,"draft":"再写","text_rev":1}`, id)); rec.Code != 409 {
			t.Errorf("edit: %d %s", rec.Code, rec.Body)
		}
		if rec := x.press(id, "草稿"); rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_uncertain") {
			t.Errorf("press: %d %s", rec.Code, rec.Body)
		}
	}
	if len(x.refs()) != sent {
		t.Errorf("sent %d more", len(x.refs())-sent)
	}
	if state, _ := x.state(done); state != draftSent {
		t.Errorf("state = %q, want sent", state)
	}
	if rec := again(x.draft(href, "新草稿"), "新草稿"); rec.Code != 200 {
		t.Errorf("a draft written after the takeover: %d %s", rec.Code, rec.Body)
	}
}

type fakeGitHub struct {
	mu       sync.Mutex
	timeline []map[string]any
	hidden   bool // the timeline has not caught up
	broken   bool // the item cannot be read
	fail     *extproto.Error
	receipt  any
	posted   map[string]int
	params   string // of the last comment
}

func (g *fakeGitHub) set(change func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change()
}

// attachGitHub adds a fake GitHub with one pull request, #42.
func (x *draftEnv) attachGitHub() *fakeGitHub {
	g := &fakeGitHub{posted: map[string]int{}, receipt: map[string]bool{"ok": true}}
	m := fakeManifest("github", "archive")
	m.Contributes.Connector.Capabilities = []string{capInboxItems}
	client, adapter := net.Pipe()
	x.t.Cleanup(func() { client.Close(); adapter.Close() })
	peer := extproto.NewPeer(client, client, "hub", nil, nil)
	remote := extproto.NewPeer(adapter, adapter, "github", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		switch method {
		case extproto.MInboxItems:
			return map[string]any{"login": "me", "items": []map[string]any{{"id": "n1", "repo": "owner/repo", "number": 42,
				"title": "Fix flaky test", "type": "Issue", "actor": "alice", "at": time.Now().Add(time.Minute)}}}, nil
		case extproto.MInboxItemsDetail:
			if g.broken {
				return nil, extproto.Errorf("offline", "no network")
			}
			shown := g.timeline
			if g.hidden {
				shown = nil
			}
			return map[string]any{"url": "https://github.com/owner/repo/pull/42", "activity": shown}, nil
		case extproto.MInboxItemsComment:
			var body struct{ Text string }
			if err := json.Unmarshal(raw, &body); err != nil {
				return nil, err
			}
			g.posted[body.Text]++
			g.params = string(raw)
			if g.fail == nil {
				g.timeline = append(g.timeline, map[string]any{"actor": "me", "at": time.Now()})
			}
			if g.fail != nil {
				return nil, g.fail
			}
			return g.receipt, nil
		}
		return nil, extproto.Errorf(extproto.ErrUnknownMethod, "unexpected method %s", method)
	}, nil)
	go peer.Serve(x.t.Context())
	go remote.Serve(x.t.Context())
	x.h.mu.Lock()
	x.h.cat[m.ID], x.h.sets[m.ID] = m, ExtSetting{ID: m.ID, Enabled: true}
	x.h.runs[m.ID] = &extRun{h: x.h, man: m, peer: peer}
	x.h.mu.Unlock()
	return g
}

func (x *draftEnv) comment(id, text string, seen bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/inbox/channel/github/comment", strings.NewReader(
		fmt.Sprintf(`{"id":"n1","login":"me","text":%q,"reminder_entry_id":%q,"draft_direct":true,"draft_replied_seen":%v}`, text, id, seen)))
	req.SetPathValue("ext", "github")
	req.SetPathValue("op", "comment")
	rec := httptest.NewRecorder()
	x.sp.s.inboxItemChannel(rec, req)
	return rec
}

const pullRequest = "#/inbox/github/owner%2Frepo%2342"

// Whatever the timeline shows, the claim alone decides whether a comment goes out.
func TestDraftCommentIsPostedOnce(t *testing.T) {
	x := newDraftEnv(t)
	g := x.attachGitHub()
	for _, hidden := range []bool{false, true} {
		text := fmt.Sprintf("comment, hidden %v", hidden)
		g.set(func() { g.hidden = hidden })
		id := x.draft(pullRequest, text)
		takeOver := x.snapshot()
		if rec := x.comment(id, text, false); rec.Code != 200 {
			t.Fatalf("comment: %d %s", rec.Code, rec.Body)
		}
		takeOver()
		if rec := x.comment(id, text, true); rec.Code != 409 || g.posted[text] != 1 {
			t.Fatalf("after the takeover: %d %s, posted %d times", rec.Code, rec.Body, g.posted[text])
		}
	}
	for name, tc := range map[string]struct {
		fail    *extproto.Error
		receipt any
		state   string
	}{
		"refused":         {fail: extproto.Errorf(extproto.ErrInternal, "GitHub 返回 403"), state: draftFailed},
		"rate limited":    {fail: extproto.Errorf(extproto.ErrInternal, "GitHub 限流，12-30 10:00:00 后可重试"), state: draftFailed},
		"unknown failure": {fail: extproto.Errorf(extproto.ErrInternal, "Bad Gateway"), state: draftUncertain},
		"no answer":       {fail: extproto.Errorf(extproto.ErrTimeout, "no answer"), state: draftUncertain},
		"empty receipt":   {state: draftUncertain},
	} {
		id := x.draft(pullRequest, name)
		g.set(func() { g.fail, g.receipt = tc.fail, tc.receipt })
		first := x.comment(id, name, true)
		state, _ := x.state(id)
		g.set(func() { g.fail, g.receipt = nil, map[string]bool{"ok": true} })
		again := x.comment(id, name, true)
		if first.Code == 200 || state != tc.state || (again.Code == 200) != (tc.state == draftFailed) {
			t.Errorf("%s: %d %s, state %q, then %d", name, first.Code, first.Body, state, again.Code)
		}
	}
}

func TestDraftCommentAfterYouAnsweredOnGitHub(t *testing.T) {
	x := newDraftEnv(t)
	g := x.attachGitHub()
	id := x.draft(pullRequest, "Second")
	x.sp.mu.Lock()
	e, err := x.sp.draftEntryLocked(id)
	x.sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	g.set(func() { // GitHub keeps whole seconds
		g.timeline = []map[string]any{{"actor": "me", "at": e.At.Truncate(time.Second)}, {"actor": "alice", "at": time.Now().Add(3 * time.Second)}}
	})
	if rec := x.comment(id, "Second", false); rec.Code != 409 || !strings.Contains(rec.Body.String(), "draft_replied") || g.posted["Second"] != 0 {
		t.Fatalf("answered already: %d %s", rec.Code, rec.Body)
	}
	if v := x.view(id); !v.Replied || v.Send.State != "" {
		t.Fatalf("view = %+v, want replied and free to send", v)
	}
	if rec := x.comment(id, "Second", true); rec.Code != 200 {
		t.Fatalf("pressed again: %d %s", rec.Code, rec.Body)
	}
	// What cannot be read does not hold the press back.
	g.set(func() { g.broken = true })
	if rec := x.comment(x.draft(pullRequest, "Third"), "Third", false); rec.Code != 200 {
		t.Fatalf("unreadable item: %d %s", rec.Code, rec.Body)
	}
}

func TestDraftDocCommentAfterALostHub(t *testing.T) {
	var out []extproto.LarkDocRequest
	answer := fakeDocReply
	sp, h, _, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
		if req.Action != "reply" {
			return fixtureSnapshot(), nil
		}
		out = append(out, req)
		return answer(req), nil
	})
	x := &draftEnv{t: t, sp: sp, h: h, conv: c.ID}
	href := "#/inbox/larkx/" + url.QueryEscape(strings.TrimPrefix(c.ID, "larkx:")) + "/second"
	id := x.draft(href, "这里我来改。")
	takeOver := x.snapshot()
	first := x.sendDoc(id, "这里我来改。", "这里我来改。")
	takeOver()
	if again := x.sendDoc(id, "这里我来改。", "这里我来改。"); first.Code != 200 || again.Code != 409 || len(out) != 1 {
		t.Fatalf("%d then %d, sent %d times", first.Code, again.Code, len(out))
	}

	// The draft is sent whole: the footer gives way, and nothing is added.
	long := strings.Repeat("甲", 3995) + "请勿发送"
	id = x.draft(href, long)
	if v := x.view(id); v.Footer != "" {
		t.Fatalf("the card promises a footer that does not fit: %q", v.Footer)
	}
	if rec := x.sendDoc(id, long, long); rec.Code != 200 || out[1].Text != long {
		t.Fatalf("long draft: %d, sent %d characters", rec.Code, len([]rune(out[1].Text)))
	}
	if got := x.view(id).Send; got.State != draftSent || got.Footer != "" {
		t.Fatalf("the card holds %+v for a comment without a footer", got)
	}
	id = x.draft(href, "短评")
	want := x.view(id).Footer
	if x.sendDoc(id, "短评", "短评"); want == "" || out[2].Text != "短评\n\n"+want || x.view(id).Send.Footer != want {
		t.Fatalf("sent %q, the card holds %+v, want footer %q", out[2].Text, x.view(id).Send, want)
	}
	if x.sendDoc(x.draft(href, "正文"), "正文", "正文\n\n多出的一段"); strings.Contains(out[3].Text, "多出的一段") || !strings.HasPrefix(out[3].Text, "正文\n\n") {
		t.Fatalf("sent %q", out[3].Text)
	}
	// Feishu shows another text than the one sent: nobody knows what is there.
	for name, change := range map[string]func(*extproto.LarkDocResult){
		"cut":      func(res *extproto.LarkDocResult) { res.Comments[0].Replies[0].Text = "正" },
		"no reply": func(res *extproto.LarkDocResult) { res.Reply = nil },
		// The connector fills the reply with the request's own text then.
		"not read again":         func(res *extproto.LarkDocResult) { res.Status, res.Comments = "refresh_failed", nil },
		"not in the comment yet": func(res *extproto.LarkDocResult) { res.Comments[0].Replies[0].ID = "older" }} {
		answer = func(req extproto.LarkDocRequest) extproto.LarkDocResult {
			res := fakeDocReply(req)
			change(&res)
			return res
		}
		id = x.draft(href, "正文")
		rec := x.sendDoc(id, "正文", "正文")
		if state, _ := x.state(id); state != draftUncertain || rec.Code == 200 {
			t.Errorf("%s: %d %s, state %q", name, rec.Code, rec.Body, state)
		}
	}
}

// Taking over from a lost hub doubts its unsent drafts; a planned switch, made
// with the last copy of a hub that had stopped, leaves them as they are.
func TestDraftsAfterRealTakeover(t *testing.T) {
	for _, planned := range []bool{true, false} {
		t.Run(fmt.Sprintf("planned %v", planned), func(t *testing.T) {
			newHub := func(name string, opts HAOptions) (*Server, *haManager, string) {
				dir := t.TempDir()
				srv := &Server{herdr: &Herdr{local: &Machine{Name: name, Local: true, Online: true}, remote: map[string]*Machine{}},
					token: name, dataDir: dir, home: dir}
				sp, err := newSuper(srv, dir)
				if err != nil {
					t.Fatal(err)
				}
				srv.setSuper(sp)
				srv.setExt(newExtHost(srv, sp, dir))
				sp.wb.ext = srv.currentExt()
				srv.auths = newAuth(sp.db, name)
				srv.ha = newHAManager(srv, sp.db, dir, opts)
				mux := http.NewServeMux()
				srv.haRoutes(mux)
				ts := httptest.NewServer(srv.haLeaseGate(mux))
				t.Cleanup(func() {
					srv.stopActiveRuntime()
					ts.Close()
					srv.currentSuper().db.Close()
				})
				srv.publicURLs = []string{ts.URL}
				return srv, srv.ha, ts.URL
			}
			const peerToken = "draft-peer"
			primary, primaryHA, primaryURL := newHub("primary", HAOptions{PeerToken: peerToken})
			standby, standbyHA, standbyURL := newHub("standby", HAOptions{Standby: true, PrimaryURL: primaryURL, PeerToken: peerToken})
			x := &draftEnv{t: t, sp: primary.currentSuper(), h: primary.currentExt()}
			id := x.draft("#/inbox/larkx/g1", "草稿")
			primary.currentSuper().flush()
			_, _, seq, sha, err := primaryHA.pushSnapshotToStandby(t.Context(), WarmStandby{ID: "s", Name: "standby", URL: standbyURL, PeerToken: peerToken}, 1)
			if err != nil {
				t.Fatal(err)
			}
			action, want := "drill", ""
			if !planned {
				action, sha, seq, want = "outage-promote", "", 0, draftUncertain
			}
			if _, err := standbyHA.PromoteLocalWithExpect(2, action, "standby", standbyURL, sha, seq); err != nil {
				t.Fatal(err)
			}
			y := &draftEnv{t: t, sp: standby.currentSuper(), h: standby.currentExt()}
			if state, draft := y.state(id); state != want || draft != "草稿" {
				t.Fatalf("state %q, draft %q, want %q", state, draft, want)
			}
			var stored string
			if err := standby.currentSuper().db.QueryRow(`SELECT COALESCE(data->>'$.inbox_reminder.send.state', '') FROM entries WHERE id = ?`, id).Scan(&stored); err != nil || stored != want {
				t.Fatalf("stored state %q, %v", stored, err)
			}
		})
	}
}
