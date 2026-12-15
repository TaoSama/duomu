package duomu

import (
	"strings"
	"testing"
)

func classifyLarkQuestion(q string) larkCommandDecision {
	return classifyLarkApproval(&Approval{Question: q})
}

func TestLarkCommandClassifierOther(t *testing.T) {
	if d := classifyLarkApproval(nil); d.Class != larkCommandOther {
		t.Fatalf("nil approval: got %+v, want Other", d)
	}
	if d := classifyLarkQuestion(""); d.Class != larkCommandOther {
		t.Fatalf("empty question: got %+v, want Other", d)
	}
	for _, q := range []string{
		"go test ./internal/collie -run '^TestLarkCommand' -count=1",
		"Run this command?\n  git status --short\n1. Yes\n2. No",
		"please review the PR and leave comments",
	} {
		d := classifyLarkQuestion(q)
		if d.Class != larkCommandOther {
			t.Fatalf("question %q: got %+v, want Other", q, d)
		}
		if d.Reason == "" {
			t.Fatalf("question %q: empty reason", q)
		}
	}
}

func TestLarkCommandClassifierGrantableBase(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
	}{
		{"record-list help form", "lark-cli base +record-list --base-token basCNx --table-id tblAbc --limit 20"},
		{"record-search", "lark-cli base +record-search --base-token b --table-id t --keyword 周报"},
		{"record-get", "lark-cli base +record-get --base-token b --table-id t --record-id rec1"},
		{"table-list", "lark-cli base +table-list --base-token b"},
		{"table-get", "lark-cli base +table-get --base-token b --table-id t"},
		{"field-list", "lark-cli base +field-list --base-token b --table-id t"},
		{"base-get", "lark-cli base +base-get --base-token b"},
		{"base-block-list", "lark-cli base +base-block-list --base-token b --parent-id blk1"},
		{"data-query", "lark-cli base +data-query --base-token b --dsl '{\"limit\":10}'"},
		{"record-upsert write", "lark-cli base +record-upsert --base-token b --table-id t --json '{\"Name\":\"x\"}'"},
		{"attached jq value", "lark-cli base +record-list --base-token b --table-id t -q.name"},
		{"record-batch-create write", "lark-cli base +record-batch-create --base-token b --table-id t --json '{\"create_records\":[]}'"},
		{"record-batch-update write", "lark-cli base +record-batch-update --base-token b --table-id t --json '{}'"},
		{"table-create write", "lark-cli base +table-create --base-token b --name 新表 --fields '[]'"},
		{"table-update write", "lark-cli base +table-update --base-token b --table-id t --name 改名"},
		{"field-create write", "lark-cli base +field-create --base-token b --table-id t --json '{}'"},
		{"field-update write", "lark-cli base +field-update --base-token b --table-id t --field-id f1 --yes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := classifyLarkQuestion(tc.cmd)
			if d.Class != larkCommandGrantable {
				t.Fatalf("got class=%v reason=%s, want Grantable", d.Class, d.Reason)
			}
			if d.Family != "lark-cli:base" {
				t.Fatalf("family=%q, want lark-cli:base", d.Family)
			}
			if d.Reason != larkReasonGrantedRead && d.Reason != larkReasonGrantedWrite {
				t.Fatalf("unexpected reason %q", d.Reason)
			}
		})
	}
}

func TestLarkCommandClassifierGrantableImReadAndAuth(t *testing.T) {
	reads := []string{
		"lark-cli im +chat-list --types p2p,group",
		"lark-cli im +chat-search --query 群名",
		"lark-cli im +chat-members-list --chat-id oc1",
		"lark-cli im +chat-messages-list --chat-id oc1 --page-size 50",
		"lark-cli im +messages-mget --message-ids om1,om2",
		"lark-cli im +messages-search --query 关键词 --page-all",
		"lark-cli im +threads-messages-list --thread omt1",
		"lark-cli im +flag-list",
		"lark-cli im +feed-shortcut-list",
		"lark-cli im +feed-group-list",
		"lark-cli im +feed-group-list-item --feed-group-id g1",
		"lark-cli im +feed-group-query-item --feed-group-id g1 --feed-id f1",
		"lark-cli auth status",
		"lark-cli auth status --json",
	}
	for _, cmd := range reads {
		d := classifyLarkQuestion(cmd)
		wantFamily := "lark-cli:im"
		if strings.HasPrefix(cmd, "lark-cli auth") {
			wantFamily = "lark-cli:auth"
		}
		if d.Class != larkCommandGrantable || d.Family != wantFamily {
			t.Fatalf("%q: got %+v, want Grantable %s", cmd, d, wantFamily)
		}
	}
}

func TestLarkCommandClassifierOutbound(t *testing.T) {
	outbound := []string{
		"lark-cli im +messages-send --chat-id oc1 --text hello",
		"lark-cli im +messages-send --user-id ou1 --markdown '**hi**'",
		"lark-cli im +messages-reply --message-id om1 --text ok",
		"lark-cli im messages forward --message-id om1 --receive-id-type chat_id --data '{}'",
		"lark-cli im messages merge_forward --message-id om1 --receive-id-type chat_id",
		"lark-cli im messages urgent_app --message-id om1 --user-id ou1",
		"lark-cli im messages urgent_phone --message-id om1 --user-id ou1",
		"lark-cli im messages urgent_sms --message-id om1 --user-id ou1",
		"lark-cli im reactions create --message-id om1 --data '{}'",
		"lark-cli im reactions delete --message-id om1 --reaction-id r1",
		"lark-cli im threads forward --thread-id omt1 --receive-id-type chat_id",
	}
	for _, cmd := range outbound {
		d := classifyLarkQuestion(cmd)
		if d.Class != larkCommandOutbound {
			t.Fatalf("%q: got class=%v reason=%s, want Outbound", cmd, d.Class, d.Reason)
		}
		if d.Family != "lark-cli:im" {
			t.Fatalf("%q: family=%q", cmd, d.Family)
		}
	}
}

func TestLarkCommandClassifierInvocationForms(t *testing.T) {
	cmd := "base +record-list --base-token b --table-id t"
	forms := []string{
		"lark-cli " + cmd,
		"/opt/lark/bin/lark-cli " + cmd,
		"/usr/local/bin/lark-cli " + cmd,
		"./lark-cli " + cmd,
		"lark-cli --profile prod " + cmd,
		"lark-cli --profile=prod " + cmd,
		"$ lark-cli " + cmd,
		"  $ lark-cli " + cmd,
		"❯ lark-cli " + cmd,
		"│   lark-cli " + cmd,
		"lark-cli " + cmd + " --profile prod",
	}
	for _, q := range forms {
		d := classifyLarkQuestion(q)
		if d.Class != larkCommandGrantable {
			t.Fatalf("%q: got %+v, want Grantable", q, d)
		}
	}
}

func TestLarkCommandClassifierQuotedSeparatorsAreData(t *testing.T) {
	cmds := []struct {
		q    string
		want larkCommandClass
	}{
		{`lark-cli base +record-list --filter-json '{"cond":"a;b&&c|d"}'`, larkCommandGrantable},
		{`lark-cli im +messages-send --text "a && b | c ; d"`, larkCommandOutbound},
		{`lark-cli base +data-query --dsl '{"filter":{"op":"and","items":[1,2]}}'`, larkCommandGrantable},
		{`lark-cli im +messages-send --data '{"content":"a;b"}'`, larkCommandOutbound},
	}
	for _, tc := range cmds {
		d := classifyLarkQuestion(tc.q)
		if d.Class != tc.want {
			t.Fatalf("%q: got %+v, want %v", tc.q, d, tc.want)
		}
	}
}

func TestLarkCommandClassifierNonCommandMentionsDoNotPanic(t *testing.T) {
	for _, q := range []string{
		"# lark-cli is documented here",
		"   # lark-cli base +record-list",
		"$ # lark-cli",
		"lark-cli # only a comment",
	} {
		d := classifyLarkQuestion(q)
		if d.Class != larkCommandBlocked {
			t.Fatalf("%q: got %+v, want Blocked", q, d)
		}
	}
}

func TestLarkCommandClassifierBlockedCompositeAndWrappers(t *testing.T) {
	cases := []struct {
		name string
		q    string
	}{
		{"semicolon", "lark-cli base +record-list --base-token b; rm -rf /tmp/x"},
		{"and-and", "lark-cli base +record-list --base-token b && lark-cli im +messages-send --text x"},
		{"or-or", "lark-cli base +record-list --base-token b || echo fallback"},
		{"pipe", "lark-cli base +record-list --base-token b | jq ."},
		{"background amp", "lark-cli base +record-list --base-token b &"},
		{"newline two commands", "lark-cli base +record-list --base-token b\nlark-cli im +messages-send --text x"},
		{"newline following command", "lark-cli base +record-list --base-token b\nrm -rf /tmp/x"},
		{"newline preceding command", "rm -rf /tmp/x\nlark-cli base +record-list --base-token b"},
		{"command after known question", "lark-cli base +record-list --base-token b\nDo you want to proceed?\nrm -rf /tmp/x"},
		{"sudo", "sudo lark-cli base +record-list --base-token b"},
		{"xargs", "find . -name x | xargs lark-cli base +record-list"},
		{"env", "env LARK_PROFILE=prod lark-cli base +record-list"},
		{"command wrapper", "command lark-cli base +record-list --base-token b"},
		{"sh -c", "sh -c 'lark-cli base +record-list --base-token b'"},
		{"bash -c double", `bash -c "lark-cli im +messages-send --text hi"`},
		{"zsh -c", "zsh -c 'lark-cli base +record-list'"},
		{"eval", "eval lark-cli base +record-list --base-token b"},
		{"command substitution", "$(lark-cli base +record-list --base-token b)"},
		{"backtick", "`lark-cli base +record-list --base-token b`"},
		{"variable expansion", "lark-cli base +record-list --base-token $TOKEN"},
		{"brace expansion", "lark-cli base +record-list --base-token ${TOKEN}"},
		{"redirect", "lark-cli base +record-list --base-token b > /tmp/out.json"},
		{"append redirect", "lark-cli base +record-list --base-token b >> /tmp/out.json"},
		{"heredoc", "lark-cli base +record-list --base-token b <<EOF\nrows\nEOF"},
		{"subshell", "(lark-cli base +record-list --base-token b)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := classifyLarkQuestion(tc.q)
			if d.Class != larkCommandBlocked {
				t.Fatalf("got %+v, want Blocked", d)
			}
			if d.Reason == "" || strings.ContainsAny(d.Reason, " \t") {
				t.Fatalf("reason must be a static token: %q", d.Reason)
			}
		})
	}
}

func TestLarkCommandClassifierBlockedShape(t *testing.T) {
	cases := []struct {
		name string
		q    string
		want string // expected stable reason fragment; "" means only Class asserted
	}{
		{"bare executable", "lark-cli", larkReasonMissingDomain},
		{"shortcut without domain", "lark-cli +record-list", larkReasonMissingDomain},
		{"profile only", "lark-cli --profile prod", larkReasonMissingDomain},
		{"unknown domain", "lark-cli docs +search --query x", larkReasonUnknownDomain},
		{"raw api get", "lark-cli api GET /open-apis/im/v1/messages", larkReasonRawAPI},
		{"raw api hiding send in data", "lark-cli api POST /open-apis/im/v1/messages --params '{\"receive_id_type\":\"chat_id\"}' --data '{\"msg_type\":\"text\",\"content\":\"{\\\"text\\\":\\\"hi\\\"}\"}'", larkReasonRawAPI},
		{"raw api hiding send in params", "lark-cli api POST /open-apis/im/v1/messages --data '{\"receive_id\":\"oc1\"}'", larkReasonRawAPI},
		{"unknown base action", "lark-cli base +delete-everything", larkReasonUnknownAction},
		{"unregistered im resource", "lark-cli im chats list --page-size 10", larkReasonUnknownAction},
		{"unregistered auth action", "lark-cli auth login", larkReasonUnknownAction},
		{"unknown flag", "lark-cli base +record-list --base-token b --bogus-flag x", larkReasonUnknownFlag},
		{"unknown short flag", "lark-cli base +record-list -z", larkReasonUnknownFlag},
		{"unknown clustered short flag", "lark-cli base +record-list -hz", larkReasonUnknownFlag},
		{"dangling value flag", "lark-cli base +record-list --base-token", larkReasonTruncated},
		{"dangling profile value", "lark-cli --profile", larkReasonTruncated},
		{"unterminated quote", `lark-cli base +record-list --filter-json '{"a":`, larkReasonUnterminatedQuote},
		{"trailing backslash", "lark-cli base +record-list --base-token b \\", larkReasonContinuation},
		{"wrapped next flag line", "lark-cli base +record-list --base-token b\n  --table-id tbl", larkReasonPossibleWrap},
		{"prose mention only", "please run the lark-cli tool later", larkReasonNotDirect},
		{"lark-cli inside longer word", "the xlark-cli-wrapper script runs", larkReasonNotDirect},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := classifyLarkQuestion(tc.q)
			if d.Class != larkCommandBlocked {
				t.Fatalf("got %+v, want Blocked", d)
			}
			if tc.want != "" && d.Reason != tc.want {
				t.Fatalf("reason=%q, want %q", d.Reason, tc.want)
			}
		})
	}
}

func TestLarkCommandClassifierRealApprovalScreens(t *testing.T) {
	screens := []struct {
		name      string
		screen    string
		wantClass larkCommandClass
		wantFam   string
	}{
		{
			name: "claude base read bash approval",
			screen: "Bash command\n" +
				"  lark-cli base +record-list --base-token bas --table-id tbl\n" +
				"Do you want to proceed?\n" +
				"❯ 1. Yes\n  2. No, and tell Claude what to do differently",
			wantClass: larkCommandGrantable, wantFam: "lark-cli:base",
		},
		{
			name: "codex send approval",
			screen: "Would you like to run the following command?\n\n" +
				"  $ lark-cli im +messages-send --chat-id oc1 --text 周报已发\n\n" +
				"› 1. Yes, proceed\n  2. No",
			wantClass: larkCommandOutbound, wantFam: "lark-cli:im",
		},
		{
			name: "agy compound blocked",
			screen: "Run this command?\n" +
				"  lark-cli base +record-list --base-token b && lark-cli im +messages-send --text x\n" +
				"> 1. Yes allow once\n  2. No",
			wantClass: larkCommandBlocked,
		},
	}
	for _, tc := range screens {
		t.Run(tc.name, func(t *testing.T) {
			a, visible := visibleApproval(tc.screen)
			if !visible {
				t.Fatal("expected visible approval")
			}
			d := classifyLarkApproval(&a)
			if d.Class != tc.wantClass {
				t.Fatalf("class=%v reason=%s question=%q", d.Class, d.Reason, a.Question)
			}
			if tc.wantFam != "" && d.Family != tc.wantFam {
				t.Fatalf("family=%q want %q", d.Family, tc.wantFam)
			}
		})
	}
}

func TestLarkCommandClassifierDoesNotUseChoices(t *testing.T) {
	// The command lives only in option text; Question has no mention -> Other.
	a := &Approval{
		Question: "Do you want to proceed?",
		Choices:  []Choice{{Label: "Allow lark-cli im +messages-send --text x"}},
	}
	if d := classifyLarkApproval(a); d.Class != larkCommandOther {
		t.Fatalf("choice-only mention must be Other, got %+v", d)
	}
}

func TestLarkCommandReasonsAreStaticTokens(t *testing.T) {
	// Every blocked reason must be a short stable token with no command data.
	blocked := []string{
		larkReasonMultiple, larkReasonRawAPI, larkReasonUnknownFlag,
		larkReasonComposite, larkReasonWrapper, larkReasonTruncated,
	}
	for _, r := range blocked {
		if r == "" || strings.ContainsAny(r, " /$`{}") {
			t.Fatalf("reason not a static token: %q", r)
		}
	}
}
