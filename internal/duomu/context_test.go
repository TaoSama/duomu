package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextUsage(t *testing.T) {
	dir := t.TempDir()
	cl := filepath.Join(dir, "c.jsonl")
	os.WriteFile(cl, []byte(`{"type":"assistant","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0,"output_tokens":5}}}
{"type":"assistant","isSidechain":true,"message":{"usage":{"input_tokens":99999}}}
{"type":"user","message":{"content":"hi"}}
{"type":"assistant","message":{"usage":{"input_tokens":731,"cache_read_input_tokens":37688,"cache_creation_input_tokens":0,"output_tokens":71}}}
`), 0o600)
	if u := contextUsage(cl, "claude", 0); u.Used != 38490 || u.Window != 200000 || u.Pct() != 19 {
		t.Fatalf("claude: %+v", u)
	}
	cx := filepath.Join(dir, "x.jsonl")
	os.WriteFile(cx, []byte(`{"type":"turn_context","payload":{"cwd":"/x","model":"gpt-6.2-sol","effort":"medium"}}
{"type":"event_msg","payload":{"type":"token_count","info":null}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":21500,"total_tokens":21619},"model_context_window":475000}}}
`), 0o600)
	if u := contextUsage(cx, "codex", 0); u.Used != 21619 || u.Window != 475000 || u.Pct() != 4 || u.Model != "gpt-6.2-sol" || u.Effort != "medium" {
		t.Fatalf("codex: %+v", u)
	}
}

func TestClaudeContextKeepsConfirmedEffort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	body := `{"type":"user","message":{"content":"<local-command-stdout>Set effort level to high (this session only)</local-command-stdout>"}}
{"type":"assistant","message":{"model":"sonnet","usage":{"input_tokens":123}}}
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if u := contextUsage(path, "claude", 0); u.Effort != "high" || u.Model != "sonnet" || u.Used != 123 {
		t.Fatalf("usage after reply without effort: %+v", u)
	}
}

func TestCollieBody(t *testing.T) {
	logged := "Another Claude session sent a message:\n" + peerEnvelope("只回复两个字：收到啦") + "\n\nThis came from another Claude session — not the user."
	if b, ok := collieBody(logged); !ok || b != "只回复两个字：收到啦" {
		t.Fatalf("got %q %v", b, ok)
	}
	if _, ok := collieBody("hello"); ok {
		t.Fatal("plain text taken as a peer message")
	}
}

func TestReplyLen(t *testing.T) {
	if n := replyLen("file-counter 做完了：6 个文件"); n != 8 {
		t.Fatalf("replyLen = %d", n)
	}
	s := Settings{ReplyWords: 100}
	s.migrateReply()
	if s.ReplyChars != 200 || s.ReplyWords != 0 {
		t.Fatalf("migrate = %+v", s)
	}
	s = Settings{}
	s.migrateReply()
	if s.ReplyChars != 200 {
		t.Fatalf("default = %d", s.ReplyChars)
	}
}

func TestReplyLenRichContent(t *testing.T) {
	body := strings.Repeat("long detail ", 110)
	for _, block := range []struct{ info, source string }{
		{"kpi", "Path \\| branch | 12/12 | " + body + "\n\n|"},
		{"timeline", "done | " + body + "\\| logs\n\nrun\x00ning | Verify\nfailed | Retry\npending | Rollout"},
		{"mermaid Rollout", "%% @note A Start here\nflowchart TD\nA[" + body + "] --> B"},
		{"mermaid Data model", "erDiagram\nHUB ||--o{ NODE : connects"},
		{"mermaid Types", "classDiagram\nHub --> Node"},
		{"mermaid Release", "gantt\ndateFormat YYYY-MM-DD\nRelease : 2026-11-01, 1d"},
		{"mermaid Ratios", "pie\n\"Hub\" : 70\n\"Node\" : 30"},
		{"svg", "<svg><text>" + body + "</text></svg>"},
		{"html-card", "<p>" + body + "</p>"},
		{"language-HTML CARD", "<p>" + body + "</p>"},
		{"HTML Preview", "<p>" + body + "</p>"},
	} {
		t.Run(block.info, func(t *testing.T) {
			if got := replyLen("已通过\n```" + block.info + "\n" + block.source + "\n```\nNext step"); got != 5 {
				t.Fatalf("replyLen = %d, want 5", got)
			}
		})
	}
	for _, tc := range []struct{ name, input, visible string }{
		{"long tilde fence", "Before\r\n~~~~html-card Title\r\n~~~\r\n~~~~ ~\r\nhidden\r\n~~~~~\r\nAfter", "Before After"},
		{"nested fold", "Before\n<details>\n<summary>Outer title</summary>\n<details><summary>Hidden title</summary>\n" + body + "\n</details>\nMore detail\n</details>\nAfter", "Before Outer title After"},
		{"open fold", "<details open>\n<summary>Visible title</summary>\nVisible body\n</details>", "Visible title Visible body"},
		{"styled summary after a blank", "<details>\n\n<summary>*Styled* title</summary>\n" + body + "\n</details>", "*Styled* title"},
		{"default summary", "<details>\n" + body + "\n</details>", ""},
		{"inline collapsed", "<details><summary>Title</summary>" + body + "</details>", "Title"},
		{"inline open on next line", "<details open>\n<summary>Title</summary>Visible body</details>", "Title Visible body"},
		{"inline malformed", "<details><summary id=x>Title</summary>" + body + "</details>", "<details><summary id=x>Title</summary>" + body + "</details>"},
		{"ordinary fence", "````markdown\n```svg\n<details>\n<summary>Literal syntax</summary>\nShow this\n</details>\n```\n````", "````markdown ```svg <details> <summary>Literal syntax</summary> Show this </details> ``` ````"},
		{"unclosed fold", "<details>\n<summary>Title</summary>\nVisible body", "<details> <summary>Title</summary> Visible body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := replyLen(tc.input), len(strings.Fields(tc.visible)); got != want {
				t.Fatalf("replyLen = %d, want %d", got, want)
			}
		})
	}
}

func TestReplyLenCountsRichFenceFallback(t *testing.T) {
	body := strings.Repeat("long detail ", 110)
	for _, tc := range []struct{ name, input string }{
		{"unclosed KPI", "```kpi\nP95 | " + body},
		{"unclosed SVG", "~~~svg\n<svg>" + body + "</svg>"},
		{"KPI with outer pipes", "```kpi\nP95 | 14ms\n| P95 | 14ms | " + body + " |\n```"},
		{"KPI with no separator", "```kpi\nP95 \\| " + body + "\n```"},
		{"timeline with third field", "```timeline\ndone | Verify | " + body + "\n```"},
		{"timeline with uppercase status", "```timeline\nDone | " + body + "\n```"},
		{"timeline with missing step", "```timeline\ndone | " + body + "\nrunning | \n```"},
		{"empty rich body", "```html-card\n\t\uFEFF\n```"},
		{"invalid SVG", "```svg\n<svg><text>" + body + "</svg>\n```"},
		{"invalid Mermaid", "```mermaid\n" + body + "\n```"},
		{"Mermaid config directive", "```mermaid\nflowchart TD\n%%{init: {}}%%\nA[" + body + "] --> B\n```"},
		{"oversize visual source", "```html-card\n" + strings.Repeat("word ", 20001) + "\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := replyLen(tc.input), len(strings.Fields(tc.input)); got != want {
				t.Fatalf("replyLen = %d, want %d", got, want)
			}
		})
	}
}

func TestWithBypass(t *testing.T) {
	cases := []struct {
		kind string
		ask  bool
		in   []string
		want string
	}{
		{"claude", false, []string{"--model", "opus"}, "--model opus --dangerously-skip-permissions"},
		{"antigravity", false, nil, "--dangerously-skip-permissions"},
		{"codex", false, []string{"-m", "x"}, "-m x --dangerously-bypass-approvals-and-sandbox"},
		{"claude", true, []string{"--model", "opus"}, "--model opus"},
		{"claude", false, []string{"--dangerously-skip-permissions"}, "--dangerously-skip-permissions"},
	}
	for _, c := range cases {
		if got := strings.Join(withBypass(c.in, c.kind, c.ask), " "); got != c.want {
			t.Errorf("withBypass(%v, %s, %v) = %q, want %q", c.in, c.kind, c.ask, got, c.want)
		}
	}
}

func TestCollieBodyOldHead(t *testing.T) {
	for _, h := range append([]string{peerHead}, oldPeerHeads...) {
		s := "<cross-session-message from-name=\"Collie\">\n" + h + "\n\nBlue\n</cross-session-message>"
		if b, ok := collieBody(s); !ok || b != "Blue" {
			t.Fatalf("%q -> %q", h[:20], b)
		}
	}
}
