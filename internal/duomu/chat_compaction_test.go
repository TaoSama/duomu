package duomu

import (
	"slices"
	"testing"
)

func TestTranscriptCompaction(t *testing.T) {
	tests := []struct {
		format string
		log    string
		kinds  []string
	}{
		{
			format: "claude",
			log: `{"type":"user","message":{"content":"Real prompt"}}
{"type":"system","subtype":"compact_boundary"}
{"type":"user","isCompactSummary":true,"isMeta":true,"message":{"content":"Marked summary"}}
{"type":"user","message":{"content":"  This session is being continued from a previous conversation that ran out of context. String summary."}}
{"type":"user","message":{"content":[{"type":"text","text":"THIS SESSION IS BEING CONTINUED FROM A PREVIOUS CONVERSATION THAT RAN OUT OF CONTEXT. Block summary."}]}}
{"type":"user","message":{"content":"Please quote: this session is being continued from a previous conversation that ran out of context."}}
{"type":"assistant","message":{"id":"a","content":[{"type":"text","text":"Normal reply"}]}}
`,
			kinds: []string{"user", "compaction", "compaction", "compaction", "user", "assistant"},
		},
		{
			format: "codex",
			log: `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"Real prompt"}]}}
{"type":"compacted","payload":{"message":"","replacement_history":[{"type":"message","role":"user","content":[{"text":"Nested context"}]},{"type":"compaction","encrypted_content":"checkpoint"}]}}
{"type":"event_msg","payload":{"type":"context_compacted"}}
{"type":"response_item","metadata":{"compaction_output":true},"payload":{"type":"message","role":"user","content":[{"text":"Marked user summary"}]}}
{"type":"response_item","metadata":{"compaction_output":true},"payload":{"type":"message","role":"assistant","content":[{"text":"Marked assistant summary"}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"Normal reply"}]}}
`,
			kinds: []string{"user", "compaction", "compaction", "assistant"},
		},
		{
			format: "agy",
			log: `{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>Real prompt</USER_REQUEST>"}
{"type":"CHECKPOINT","source":"SYSTEM","content":"Checkpoint body"}
{"type":"PLANNER_RESPONSE","source":"MODEL","content":"Normal reply"}
`,
			kinds: []string{"user", "assistant"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.format, func(t *testing.T) {
			msgs := parse(t, tc.format, tc.log)
			var got []string
			for _, m := range msgs {
				got = append(got, m.Kind)
				if m.Kind == "compaction" && (!m.compact || m.Text == "") {
					t.Errorf("invalid compaction message: %+v", m)
				}
			}
			if !slices.Equal(got, tc.kinds) {
				t.Errorf("message kinds = %v, want %v", got, tc.kinds)
			}
		})
	}
}
