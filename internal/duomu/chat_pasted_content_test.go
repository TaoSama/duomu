package duomu

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUnwrapPastedContent(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "claude_2_1_337_matching_id_with_outer_newlines",
			in:   "\n\n<pasted_content id=\"0cab\">\n[collie] 1 new event\n\n#t38703 · ext:lark-bot · 22:43\n你好\n</pasted_content id=\"0cab\">\n",
			want: "[collie] 1 new event\n\n#t38703 · ext:lark-bot · 22:43\n你好",
		},
		{
			name: "open_attr_plain_close",
			in:   "<pasted_content id=\"0cab\">\nhello world\n</pasted_content>",
			want: "hello world",
		},
		{
			name: "no_attrs",
			in:   "<pasted_content>\nhello world\n</pasted_content>",
			want: "hello world",
		},
		{
			name: "leading_and_trailing_prose",
			in:   "请看这段报错：\n\n<pasted_content id=\"1a2b\">\nerror: boom\nline 2\n</pasted_content id=\"1a2b\">\n\n怎么修？",
			want: "请看这段报错：\n\nerror: boom\nline 2\n\n怎么修？",
		},
		{
			name: "inline_single_line",
			in:   "before <pasted_content id=\"1a2b\">middle</pasted_content id=\"1a2b\"> after",
			want: "before middle after",
		},
		{
			name: "multiple_blocks_with_middle_text",
			in:   "\n\n<pasted_content id=\"a1\">\nfirst\n</pasted_content id=\"a1\">\n\nmiddle\n\n<pasted_content id=\"b2\">\nsecond\n</pasted_content id=\"b2\">\n",
			want: "first\n\nmiddle\n\nsecond",
		},
		{
			name: "multiple_adjacent_blocks",
			in:   "<pasted_content id=\"a1\">\nfirst\n</pasted_content id=\"a1\">\n<pasted_content id=\"b2\">\nsecond\n</pasted_content id=\"b2\">",
			want: "first\nsecond",
		},
		{
			name: "nested_different_ids",
			in:   "<pasted_content id=\"outer\">\n<pasted_content id=\"inner\">\nhello\n</pasted_content id=\"inner\">\n</pasted_content id=\"outer\">",
			want: "hello",
		},
		{
			name: "nested_same_id",
			in:   "<pasted_content id=\"same\">\n<pasted_content id=\"same\">\nhello\n</pasted_content id=\"same\">\n</pasted_content id=\"same\">",
			want: "hello",
		},
		{
			name: "nested_no_attrs_with_outer_text",
			in:   "<pasted_content>\nouter before\n<pasted_content>\ninner\n</pasted_content>\nouter after\n</pasted_content>",
			want: "outer before\ninner\nouter after",
		},
		{
			name: "nested_mixed_open_attr_plain_close",
			in:   "<pasted_content id=\"outer\">\n<pasted_content id=\"inner\">\nbody\n</pasted_content>\n</pasted_content>",
			want: "body",
		},
		{
			name: "outer_wrap_preserves_literal_unclosed_tag",
			in:   "\n\n<pasted_content id=\"abcd\">\n[collie] 1 new event\n\n#t38726 · chat:main\nWrapped in <pasted_content id=\"0cab\"> tag\n</pasted_content id=\"abcd\">\n",
			want: "[collie] 1 new event\n\n#t38726 · chat:main\nWrapped in <pasted_content id=\"0cab\"> tag",
		},
		{
			name: "crlf_newlines",
			in:   "\r\n<pasted_content id=\"0cab\">\r\nline1\r\nline2\r\n</pasted_content id=\"0cab\">\r\n",
			want: "line1\r\nline2",
		},
		{
			name: "empty_block",
			in:   "<pasted_content id=\"0cab\">\n\n</pasted_content id=\"0cab\">",
			want: "",
		},
		{
			name: "mismatched_close_id_not_unwrapped",
			in:   "<pasted_content id=\"a\">\nhello\n</pasted_content id=\"b\">",
			want: "<pasted_content id=\"a\">\nhello\n</pasted_content id=\"b\">",
		},
		{
			name: "similar_tag_prefix_untouched",
			in:   "<pasted_content_extra>hello</pasted_content_extra>",
			want: "<pasted_content_extra>hello</pasted_content_extra>",
		},
		{
			name: "system_noise_tags_untouched",
			in:   "<system-reminder>keep hidden</system-reminder>",
			want: "<system-reminder>keep hidden</system-reminder>",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unwrapPastedContent(tc.in); got != tc.want {
				t.Fatalf("unwrapPastedContent(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestClaudePastedContentTranscriptAndReplyForTrigger(t *testing.T) {
	marshalLine := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}

	turn1Prompt := "\n\n<pasted_content id=\"0cab\">\n[collie] 1 new event\n\n#t38679 · ext:lark-bot · 22:37\nCollie 飞书投递标记（v2） source=lark-bot actor=owner mode=owner trigger=t38679\n  [飞书机器人 · 你和 bot 的私聊 · 你 22:37] 你好\n</pasted_content id=\"0cab\">\n"
	turn2Prompt := "\n\n<pasted_content id=\"0cab\">\n[collie] 1 new event\n\n#t38703 · ext:lark-bot · 22:43\nCollie 飞书投递标记（v2） source=lark-bot actor=owner mode=owner trigger=t38703\n  [飞书机器人 · 你和 bot 的私聊 · 你 22:43] 测试一下卡片回复，简短回复收到即可\n</pasted_content id=\"0cab\">\n"

	p := filepath.Join(t.TempDir(), "claude-pasted.jsonl")
	var log strings.Builder
	// System XML noise must still be filtered out.
	log.WriteString(marshalLine(map[string]any{"type": "user", "message": map[string]any{"content": "<command-name>/clear</command-name>"}}))
	log.WriteString(marshalLine(map[string]any{"type": "user", "message": map[string]any{"content": "<local-command-stdout>Set effort level to high</local-command-stdout>"}}))
	log.WriteString(marshalLine(map[string]any{"type": "user", "message": map[string]any{"content": "<system-reminder>internal</system-reminder>"}}))
	// Turn 1: wrapped in <pasted_content id="0cab">
	log.WriteString(marshalLine(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": turn1Prompt}}))
	log.WriteString(marshalLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "m1", "role": "assistant", "content": []map[string]any{{"type": "text", "text": "你好！我是助手。"}}}}))
	if err := os.WriteFile(p, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	tr := newTranscript(p, "claude")
	tr.update()
	if got := tr.replyForTrigger("t38679"); got != "你好！我是助手。" {
		t.Fatalf("after turn 1 replyForTrigger(t38679) = %q, want %q", got, "你好！我是助手。")
	}

	// Append turn 2 with another <pasted_content id="0cab"> user message and assistant reply.
	log.WriteString(marshalLine(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": turn2Prompt}}))
	log.WriteString(marshalLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "m2", "role": "assistant", "content": []map[string]any{{"type": "text", "text": "收到 ✅ 卡片回复正常。"}}}}))
	if err := os.WriteFile(p, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	tr.update()
	msgs := tr.view()
	if len(msgs) != 4 {
		t.Fatalf("got %d messages, want 4: %+v", len(msgs), msgs)
	}
	if msgs[0].Kind != "user" || !strings.HasPrefix(msgs[0].Text, "[collie] 1 new event\n\n#t38679 · ") || strings.Contains(msgs[0].Text, "pasted_content") {
		t.Fatalf("msg[0] = %+v", msgs[0])
	}
	if msgs[2].Kind != "user" || !strings.HasPrefix(msgs[2].Text, "[collie] 1 new event\n\n#t38703 · ") || strings.Contains(msgs[2].Text, "pasted_content") {
		t.Fatalf("msg[2] = %+v", msgs[2])
	}
	if got := tr.replyForTrigger("t38703"); got != "收到 ✅ 卡片回复正常。" {
		t.Fatalf("replyForTrigger(t38703) = %q, want %q", got, "收到 ✅ 卡片回复正常。")
	}
	if got := tr.replyForTrigger("t38679"); got != "" {
		t.Fatalf("stale trigger replyForTrigger(t38679) = %q, want empty", got)
	}
}

func TestClaudePastedContentBlocksQueuedAndNoise(t *testing.T) {
	tr := newTranscript("", "claude")

	// User blocks with pasted text and an image.
	if !tr.claudeLine([]byte(`{"type":"user","message":{"content":[{"type":"image","source":{}},{"type":"text","text":"\n\n<pasted_content id=\"731f\">\n[collie] 1 new event\n\n#t9001 · ext:lark-bot · 12:00\n看图\n</pasted_content id=\"731f\">\n"}]}}`)) {
		t.Fatal("user block with pasted_content was dropped")
	}
	if !tr.claudeLine([]byte(`{"type":"assistant","message":{"id":"a1","content":[{"type":"text","text":"看到了"}]}}`)) {
		t.Fatal("assistant reply not added")
	}
	if got := tr.replyForTrigger("t9001"); got != "看到了" {
		t.Fatalf("block replyForTrigger(t9001) = %q, want %q", got, "看到了")
	}

	// queued_command attachment (string and blocks) wrapped in pasted_content.
	if !tr.claudeLine([]byte(`{"type":"attachment","attachment":{"type":"queued_command","prompt":"<pasted_content id=\"9acb\">\n[collie] 1 new event\n\n#t9002 · ext:lark-bot · 12:01\n排队消息\n</pasted_content id=\"9acb\">","origin":{"kind":"human"}}}`)) {
		t.Fatal("queued_command string with pasted_content was dropped")
	}
	if !tr.claudeLine([]byte(`{"type":"assistant","message":{"id":"a2","content":[{"type":"text","text":"排队已回复"}]}}`)) {
		t.Fatal("assistant reply 2 not added")
	}
	if got := tr.replyForTrigger("t9002"); got != "排队已回复" {
		t.Fatalf("queued_command replyForTrigger(t9002) = %q, want %q", got, "排队已回复")
	}
	if !tr.claudeLine([]byte(`{"type":"attachment","attachment":{"type":"queued_command","prompt":[{"type":"text","text":"<pasted_content id=\"9acb\">\n块级排队\n</pasted_content id=\"9acb\">"}],"origin":{"kind":"human"}}}`)) {
		t.Fatal("queued_command blocks with pasted_content was dropped")
	}

	// queue-operation preview unwraps pasted_content while still filtering system XML tags.
	tr.claudeLine([]byte(`{"type":"queue-operation","operation":"enqueue","content":"<task-notification>internal</task-notification>"}`))
	tr.claudeLine([]byte(`{"type":"queue-operation","operation":"enqueue","content":"<pasted_content id=\"731f\">\n排队预览\n</pasted_content id=\"731f\">"}`))
	if got := tr.claudeQueuePreview(); !slices.Equal(got, []string{"排队预览"}) {
		t.Fatalf("claudeQueuePreview() = %q, want [排队预览]", got)
	}

	// Empty pasted_content or system noise inside user line must still be dropped.
	before := len(tr.msgs)
	for _, line := range []string{
		`{"type":"user","message":{"content":"<pasted_content id=\"0cab\">\n   \n</pasted_content id=\"0cab\">"}}`,
		`{"type":"user","message":{"content":"<command-name>/status</command-name>"}}`,
		`{"type":"user","message":{"content":"<local-command-stdout>ok</local-command-stdout>"}}`,
		`{"type":"user","message":{"content":"<system-reminder>hidden</system-reminder>"}}`,
		`{"type":"user","message":{"content":[{"type":"text","text":"<system-reminder>hidden</system-reminder>"}]}}`,
	} {
		if tr.claudeLine([]byte(line)) {
			t.Fatalf("expected noise line to be ignored: %s", line)
		}
	}
	if len(tr.msgs) != before {
		t.Fatalf("noise lines changed message count from %d to %d", before, len(tr.msgs))
	}
}
