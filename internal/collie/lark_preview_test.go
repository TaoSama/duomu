package collie

import (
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
			name:    "dm send with markdown keeps the source markup",
			command: `lark-cli im +messages-send --user-id ou_7 --markdown '**hi** there'`,
			wantID:  "ou_7", wantKind: "dm", wantBody: "**hi** there",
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
			name:    "mentions merge explicit ids, at tags and plain at names",
			command: `lark-cli im +messages-send --chat-id oc_1 --at-chatter-ids ou_a,ou_b --text '<at user_id="ou_x">张三</at> @李四 and mail a@b.example'`,
			wantID:  "oc_1", wantKind: "group",
			wantBody:     `<at user_id="ou_x">张三</at> @李四 and mail a@b.example`,
			wantMentions: []string{"ou_a", "ou_b", "张三", "李四"},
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
			if tc.wantMentions != nil && strings.Join(p.Mentions, "|") != strings.Join(tc.wantMentions, "|") {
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
	}
	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			if p := outboundMessagePreview(previewApproval(command)); p != nil {
				t.Fatalf("expected no preview, got %+v", p)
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

	srv := &Server{ext: &extHost{store: store}}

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
	if reply.TargetName != "项目群" || reply.TargetID != "oc_1" || reply.TargetKind != "group" {
		t.Fatalf("reply enrichment = %+v", reply)
	}

	unknown := outboundMessagePreview(previewApproval(`lark-cli im +messages-send --chat-id oc_404 --text hi`))
	srv.enrichOutboundPreview(unknown)
	if unknown.TargetName != "" || unknown.TargetID != "oc_404" {
		t.Fatalf("unknown id must stay visible, got %+v", unknown)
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
