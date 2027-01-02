package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func previewApproval(command string) *Approval {
	return &Approval{Title: "Run this command?", Question: "Run this command?\n  " + command}
}

func TestOutboundPreviewParsesStaticSendsAndReplies(t *testing.T) {
	cases := []struct {
		name         string
		command      string
		wantID       string
		wantKind     string
		wantBody     string
		wantMentions []string
	}{
		{
			name:    "group send with text",
			command: `lark-cli im +messages-send --chat-id oc_1 --text "hello world"`,
			wantID:  "oc_1", wantKind: "group", wantBody: "hello world",
		},
		{
			name:    "reply needs the parent message id",
			command: `lark-cli im +messages-reply --message-id om_1 --text ok`,
			wantID:  "om_1", wantKind: "reply", wantBody: "ok",
		},
		{
			name:    "content json text field",
			command: `lark-cli im +messages-send --chat-id oc_1 --content '{"text":"plain body"}'`,
			wantID:  "oc_1", wantKind: "group", wantBody: "plain body",
		},
		{
			name:    "mentions come from at tags only; plain at text stays text",
			command: `lark-cli im +messages-send --chat-id oc_1 --text '<at user_id="ou_x">张三</at>、<at user_id="all"></at> @李四 and mail a@b.example'`,
			wantID:  "oc_1", wantKind: "group",
			wantBody:     `<at user_id="ou_x">张三</at>、<at user_id="all"></at> @李四 and mail a@b.example`,
			wantMentions: []string{"张三", "all"},
		},
		{
			name:    "unsupported mention tags are preserved without mention labels",
			command: `lark-cli im +messages-send --chat-id oc_1 --text 'hi <at id="ou_alice">Alice</at><at open_id="ou_alice">Alice</at><at user_id="ou_alice"/>'`,
			wantID:  "oc_1", wantKind: "group", wantBody: `hi <at id="ou_alice">Alice</at><at open_id="ou_alice">Alice</at><at user_id="ou_alice"/>`,
		},
		{
			name:    "equals form and option ordering do not matter",
			command: `lark-cli --profile work im +messages-send --text=hi --chat-id=oc_2 --json`,
			wantID:  "oc_2", wantKind: "group", wantBody: "hi",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := outboundMessagePreview(previewApproval(tc.command))
			if p == nil {
				t.Fatal("expected a preview, got nil")
			}
			if p.TargetID != tc.wantID || p.TargetKind != tc.wantKind || p.Body != tc.wantBody {
				t.Fatalf("preview = id %q kind %q body %q", p.TargetID, p.TargetKind, p.Body)
			}
			if strings.Join(p.Mentions, "|") != strings.Join(tc.wantMentions, "|") {
				t.Fatalf("mentions = %v, want %v", p.Mentions, tc.wantMentions)
			}
			if p.Truncated {
				t.Fatal("short body must not be flagged truncated")
			}
		})
	}
}

func TestOutboundPreviewRejectsDynamicOrAmbiguousCalls(t *testing.T) {
	commands := []string{
		// classifier-level blocks: not a provably static direct command
		`lark-cli im +messages-send --chat-id oc_1 --text "$HOME/x"`,
		"lark-cli im +messages-send --chat-id oc_1 --text `whoami`",
		`lark-cli im +messages-send --chat-id oc_1 --text "a" && lark-cli im +messages-send --chat-id oc_2 --text "b"`,
		`sudo lark-cli im +messages-send --chat-id oc_1 --text a`,
		// outbound-classified calls whose payload cannot be read as plain text
		`lark-cli im +messages-send --chat-id oc_1 --data '{"path":"/im/v1/messages"}'`,
		`lark-cli im +messages-send --chat-id oc_1 --dsl '{"config":{}}' --text a`,
		`lark-cli im +messages-send --chat-id oc_1 --attachment f.png --text a`,
		`lark-cli im +messages-send --chat-id oc_1 --file body.txt`,
		// ambiguous or incomplete message specification
		`lark-cli im +messages-send --chat-id oc_1 --user-id ou_1 --text a`,
		`lark-cli im +messages-send --text a`,
		`lark-cli im +messages-send --chat-id oc_1 --text a --text b`,
		`lark-cli im +messages-send --chat-id oc_1 --text a --content '{"text":"b"}'`,
		`lark-cli im +messages-send --chat-id oc_1 --content 'not-json'`,
		`lark-cli im +messages-send --chat-id oc_1 --content '{"other":1}'`,
		`lark-cli im +messages-reply --text ok`,
		`lark-cli im +messages-send --chat-id oc_1 --text`,
		// a positional after -- is not a provable flag payload
		`lark-cli im +messages-send --chat-id oc_1 --text a -- positional`,
		// repeated recipients are ambiguous: pflag keeps the last value, so the
		// first one must never be presented as the real target
		`lark-cli im +messages-send --chat-id oc_first --chat-id oc_second --text hello`,
		`lark-cli im +messages-send --user-id ou_first --user-id ou_second --text hello`,
		`lark-cli im +messages-reply --message-id om_first --message-id om_second --text hello`,
		// a text field inside a non-text payload is not the rendered body
		`lark-cli im +messages-send --chat-id oc_1 --msg-type interactive --content '{"text":"preview-only text","elements":[]}'`,
		`lark-cli im +messages-send --chat-id oc_1 --msg-type post --content '{"text":"preview-only text","zh_cn":{"title":"Actual title","content":[]}}'`,
		`lark-cli im +messages-reply --message-id om_1 --msg-type interactive --content '{"text":"preview-only text","elements":[]}'`,
		`lark-cli im +messages-send --user-id ou_7 --markdown '**hi** there'`,
		`lark-cli im +messages-reply --message-id om_1 --msg-type text --markdown '# Title'`,
		`lark-cli im +messages-send --chat-id oc_1 --text $'bad\u'`,
		`lark-cli im +messages-send --chat-id oc_1 --text $'bad\U00110000'`,
		// file/stdin payloads are read at runtime and cannot be read here
		`lark-cli im +messages-send --chat-id oc_1 --text @body.txt`,
		`lark-cli im +messages-send --chat-id oc_1 --markdown -`,
		`lark-cli im +messages-send --chat-id oc_1 --content @payload.json`,
		// at-chatter-ids belongs to messages-search; send/reply reject it
		`lark-cli im +messages-send --chat-id oc_1 --at-chatter-ids ou_x --text hi`,
	}
	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			if p := outboundMessagePreview(previewApproval(command)); p != nil {
				t.Fatalf("expected no preview, got %+v", p)
			}
		})
	}
}

func TestOutboundPreviewBodyMatchesShellDecoding(t *testing.T) {
	cases := []struct {
		name    string
		command string
		want    string
	}{
		{
			name:    "ansi-c hex, newline and surrounding whitespace",
			command: "lark-cli im +messages-send --chat-id oc_1 --text $'  \\x41你\\nend  '",
			want:    "  A你\nend  ",
		},
		{
			name:    "ansi-c unicode escape",
			command: "lark-cli im +messages-send --chat-id oc_1 --text $'\\u4f60好'",
			want:    "你好",
		},
		{
			name:    "ansi-c short unicode escapes",
			command: `lark-cli im +messages-reply --message-id om_1 --text $'\u41|\U42|\U0001F415'`,
			want:    "A|B|🐕",
		},
		{
			name:    "double quotes keep inner whitespace literally",
			command: `lark-cli im +messages-send --chat-id oc_1 --text "  pad  "`,
			want:    "  pad  ",
		},
		{
			name:    "doubled at is a literal at, not a file reference",
			command: `lark-cli im +messages-send --chat-id oc_1 --text '@@home/docs'`,
			want:    "@home/docs",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := outboundMessagePreview(previewApproval(tc.command))
			if p == nil {
				t.Fatal("expected a preview")
			}
			if p.Body != tc.want {
				t.Fatalf("body = %q, want %q", p.Body, tc.want)
			}
		})
	}
}

func TestOutboundPreviewSkipsNonOutboundAndUnrelatedApprovals(t *testing.T) {
	for _, command := range []string{
		`lark-cli im +chat-list`,
		`lark-cli base +record-list --base-token app --table-id tbl`,
	} {
		if p := outboundMessagePreview(previewApproval(command)); p != nil {
			t.Fatalf("grantable command must not preview: %+v", p)
		}
	}
	if p := outboundMessagePreview(&Approval{Question: "run rm -rf /tmp/cache?"}); p != nil {
		t.Fatalf("unrelated approval must not preview: %+v", p)
	}
}

func TestOutboundPreviewTruncatesLongBodies(t *testing.T) {
	long := strings.Repeat("好", outboundPreviewMaxBodyRunes+50)
	p := outboundMessagePreview(previewApproval(`lark-cli im +messages-send --chat-id oc_1 --text "` + long + `"`))
	if p == nil {
		t.Fatal("expected a preview")
	}
	if !p.Truncated {
		t.Fatal("long body must be flagged truncated")
	}
	if n := len([]rune(p.Body)); n != outboundPreviewMaxBodyRunes {
		t.Fatalf("kept %d runes, want %d", n, outboundPreviewMaxBodyRunes)
	}
}

func TestOutboundPreviewEnrichmentResolvesLocalNames(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := newExtStore(db)
	store.mu.Lock()
	store.convs["ext:larkx:oc_1"] = &InboxConv{ID: "ext:larkx:oc_1", Ext: "larkx", Chat: "oc_1", Name: "项目群", Kind: "group"}
	store.convs["ext:larkx:ou_2"] = &InboxConv{ID: "ext:larkx:ou_2", Ext: "larkx", Chat: "ou_2", Name: "王五", Kind: "dm"}
	store.mu.Unlock()
	store.addMsg(InboxMsg{ID: "om_9", Conv: "ext:larkx:oc_1", At: time.Now(), Text: "parent"})

	srv := &Server{}
	srv.setExt(&extHost{store: store})

	group := outboundMessagePreview(previewApproval(`lark-cli im +messages-send --chat-id oc_1 --text hi`))
	srv.enrichOutboundPreview(group)
	if group.TargetName != "项目群" || group.TargetKind != "group" {
		t.Fatalf("group enrichment = %+v", group)
	}

	dm := outboundMessagePreview(previewApproval(`lark-cli im +messages-send --user-id ou_2 --text hi`))
	srv.enrichOutboundPreview(dm)
	if dm.TargetName != "王五" || dm.TargetKind != "dm" {
		t.Fatalf("dm enrichment = %+v", dm)
	}

	reply := outboundMessagePreview(previewApproval(`lark-cli im +messages-reply --message-id om_9 --text hi`))
	srv.enrichOutboundPreview(reply)
	if reply.TargetName != "项目群" || reply.TargetID != "om_9" || reply.TargetKind != "reply" {
		t.Fatalf("reply keeps its id and kind, only the name is filled: %+v", reply)
	}

	unknown := outboundMessagePreview(previewApproval(`lark-cli im +messages-send --chat-id oc_404 --text hi`))
	srv.enrichOutboundPreview(unknown)
	if unknown.TargetName != "" || unknown.TargetID != "oc_404" {
		t.Fatalf("unknown id must stay visible, got %+v", unknown)
	}
}

func TestOutboundPreviewEnrichmentFailsClosedOnAmbiguity(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := newExtStore(db)
	now := time.Now()
	// One message id stored under two conversations: the primary key is
	// (conv, id), so a global id lookup can match more than one row.
	store.addMsg(InboxMsg{ID: "om_shared", Conv: "ext:larkx:oc_one", At: now, Text: "a"})
	store.addMsg(InboxMsg{ID: "om_shared", Conv: "ext:larkx:oc_two", At: now, Text: "b"})
	store.mu.Lock()
	store.convs["ext:larkx:oc_one"] = &InboxConv{Ext: "larkx", Chat: "oc_shared", Name: "First Feishu chat"}
	store.convs["ext:larkx:oc_two"] = &InboxConv{Ext: "larkx", Chat: "oc_shared", Name: "Second Feishu chat"}
	store.mu.Unlock()
	srv := &Server{}
	srv.setExt(&extHost{store: store})

	reply := outboundMessagePreview(previewApproval(`lark-cli im +messages-reply --message-id om_shared --text hi`))
	srv.enrichOutboundPreview(reply)
	if reply.TargetName != "" || reply.TargetID != "om_shared" || reply.TargetKind != "reply" {
		t.Fatalf("ambiguous reply must keep its raw id: %+v", reply)
	}

	send := outboundMessagePreview(previewApproval(`lark-cli im +messages-send --chat-id oc_shared --text hi`))
	srv.enrichOutboundPreview(send)
	if send.TargetName != "" || send.TargetID != "oc_shared" {
		t.Fatalf("ambiguous chat id must not be named: %+v", send)
	}
}

func TestOutboundPreviewEnrichmentUsesOnlyFeishu(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	store := newExtStore(db)
	srv := &Server{}
	srv.setExt(&extHost{store: store})
	for _, source := range []struct{ ext, want string }{{"other", ""}, {"larkx", "Feishu"}} {
		conv := convID(source.ext, "oc_shared")
		store.mu.Lock()
		store.convs[conv] = &InboxConv{ID: conv, Ext: source.ext, Chat: "oc_shared", Name: source.want + " chat"}
		store.mu.Unlock()
		store.addMsg(InboxMsg{ID: "om_shared", Conv: conv, At: time.Now()})
		for _, target := range []struct{ kind, id string }{{"group", "oc_shared"}, {"reply", "om_shared"}} {
			preview := &OutboundPreview{TargetID: target.id, TargetKind: target.kind}
			srv.enrichOutboundPreview(preview)
			want := ""
			if source.want != "" {
				want = source.want + " chat"
			}
			if preview.TargetName != want || preview.TargetID != target.id || preview.TargetKind != target.kind {
				t.Errorf("%s/%s: got %+v, want name %q and unchanged target", source.ext, target.kind, preview, want)
			}
		}
	}
}

func TestPresentApprovalAttachesPreviewWithoutChangingChoices(t *testing.T) {
	sp, _, w, _ := decisionTestSuper(t)
	a := previewApproval(`lark-cli im +messages-send --chat-id oc_1 --text "hello world"`)
	a.Choices = []Choice{{Label: "Yes, allow once", Text: "1"}, {Label: "No", Text: "2"}}
	got := sp.s.presentApproval(*a, w.PaneID)
	if got.CommandBoundary != commandBoundaryOutbound {
		t.Fatalf("boundary = %q, want outbound", got.CommandBoundary)
	}
	if got.MessagePreview == nil || got.MessagePreview.TargetID != "oc_1" || got.MessagePreview.Body != "hello world" {
		t.Fatalf("missing preview: %+v", got.MessagePreview)
	}
	if len(got.Choices) != 2 {
		t.Fatalf("preview must not alter choices, got %d", len(got.Choices))
	}

	blocked := previewApproval(`lark-cli im +messages-send --chat-id oc_1 --data '{"path":"/im/v1/messages"}'`)
	blocked.Choices = a.Choices
	if got := sp.s.presentApproval(*blocked, w.PaneID); got.MessagePreview != nil {
		t.Fatalf("unprovable command must carry no preview: %+v", got.MessagePreview)
	}
}

func TestOutboundPreviewRemotePaneUsesHubRecipientData(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	setLarkCommandDialog(f, w, `lark-cli im +messages-reply --message-id om_parent --text '收到，继续跟进'`)
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := newExtStore(db)
	store.mu.Lock()
	store.convs["ext:larkx:oc_1"] = &InboxConv{ID: "ext:larkx:oc_1", Ext: "larkx", Chat: "oc_1", Name: "项目群", Kind: "group"}
	store.mu.Unlock()
	store.addMsg(InboxMsg{ID: "om_parent", Conv: "ext:larkx:oc_1", At: time.Now(), Text: "parent"})
	sp.s.setExt(&extHost{store: store})

	node := &Server{herdr: sp.s.herdr, node: true}
	hub, machine := remoteNode(t, f, node.NodeRoutes(), true)
	sp.s.herdr = hub
	w.PaneID = join(w.PaneID, machine.ID)
	mux := http.NewServeMux()
	mux.Handle(paneAskRoute, sp.s.routed(sp.s.paneAsk))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/panes/"+w.PaneID+"/ask", nil))
	var got struct {
		Approval Approval `json:"approval"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("remote ask = %d %s", rec.Code, rec.Body.String())
	}
	p := got.Approval.MessagePreview
	if p == nil {
		t.Fatal("remote node lost the outbound preview")
	}
	if p.TargetName != "项目群" || p.TargetID != "om_parent" || p.TargetKind != "reply" {
		t.Errorf("hub must name the recipient while keeping reply semantics: %+v", p)
	}
}
