package duomu

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	codexFailedLine     = `{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":{"message":"usage limit reached"}}}` + "\n"
	codexErrorEventLine = `{"type":"event_msg","payload":{"type":"error","message":"usage limit reached"}}` + "\n"
	codexStartedLine    = `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n"
	codexEmptyEndLine   = `{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null}}` + "\n"
	codexThinkingLine   = `{"type":"response_item","payload":{"type":"reasoning","summary":[]}}` + "\n"
	claudeFailedLine    = `{"type":"assistant","isApiErrorMessage":true,"error":"rate_limit","message":{"id":"m9","stop_reason":"stop_sequence","content":[{"type":"text","text":"limit reached"}]}}` + "\n"
)

func claudeUserTurnLine(trigger string) string {
	text, _ := json.Marshal("[collie] 1 new event\n\n#" + trigger + " · ext:larkx · from user · 21:00\ntest")
	return `{"type":"user","message":{"content":` + string(text) + `}}` + "\n"
}

func claudeAssistantLine(stop, blocks string) string {
	return `{"type":"assistant","message":{"id":"m1","stop_reason":"` + stop + `","content":[` + blocks + `]}}` + "\n"
}

func TestProveTurn(t *testing.T) {
	codex, claude := codexUserTurnLine("t1", "test"), claudeUserTurnLine("t1")
	tool := func(name string) string { return codexToolCallLine("a", name, map[string]string{"file_path": "a"}) }
	claudeTool := func(name string) string {
		return claudeAssistantLine("tool_use", `{"type":"tool_use","id":"x","name":"`+name+`","input":{}}`)
	}
	for _, tc := range []struct {
		name, format, body string
		outcome            turnOutcome
		safe               bool
	}{
		{"codex failed", "codex", codexStartedLine + codex + codexFailedLine, turnOutcomeFailed, true},
		{"codex error event then empty end", "codex", codex + codexErrorEventLine + codexEmptyEndLine, turnOutcomeFailed, true},
		{"codex older turn used tools", "codex", codexUserTurnLine("t0", "old") + tool("Read") + codexEmptyEndLine + codex + codexFailedLine, turnOutcomeFailed, true},
		{"codex not ended", "codex", codex, turnOutcomeOpen, false},
		{"codex started again", "codex", codex + codexFailedLine + codexStartedLine, turnOutcomeOpen, false},
		{"codex ended without a stated error", "codex", codex + codexEmptyEndLine, turnOutcomeUnknown, false},
		{"codex interrupted", "codex", codex + `{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}` + "\n", turnOutcomeUnknown, false},
		{"codex answered", "codex", codex + codexConvAssistantLine("FINAL") + `{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"FINAL"}}` + "\n", turnOutcomeComplete, false},
		{"codex thinking", "codex", codex + codexThinkingLine + codexFailedLine, turnOutcomeFailed, false},
		{"codex narration", "codex", codex + codexConvAssistantLine("MID") + codexFailedLine, turnOutcomeFailed, false},
		{"codex Read", "codex", codex + tool("Read") + codexFailedLine, turnOutcomeFailed, false},
		{"codex MCP", "codex", codex + tool("mcp__team__get_and_execute") + codexFailedLine, turnOutcomeFailed, false},
		{"codex command item only", "codex", codex + `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution"}}}` + "\n" + codexFailedLine, turnOutcomeFailed, false},
		{"codex unknown record", "codex", codex + `{"type":"event_msg","payload":{"type":"brand_new"}}` + "\n" + codexFailedLine, turnOutcomeFailed, false},
		{"codex broken line", "codex", codex + "{oops\n" + codexFailedLine, turnOutcomeFailed, false},
		{"codex half-written tail", "codex", codex + strings.TrimSuffix(codexFailedLine, "\n"), turnOutcomeUnknown, false},
		{"codex newer turn", "codex", codex + codexFailedLine + codexUserTurnLine("t2", "next"), turnOutcomeUnknown, false},
		{"codex other turn only", "codex", codexUserTurnLine("t2", "next") + codexFailedLine, turnOutcomeUnknown, false},
		{"claude failed", "claude", claude + claudeFailedLine, turnOutcomeFailed, true},
		{"claude not ended", "claude", claude, turnOutcomeOpen, false},
		{"claude retrying", "claude", claude + claudeFailedLine + `{"type":"api-request"}` + "\n", turnOutcomeOpen, false},
		{"claude thinking", "claude", claude + claudeAssistantLine("", `{"type":"thinking","thinking":"x"}`) + claudeFailedLine, turnOutcomeFailed, false},
		{"claude narration", "claude", claude + claudeAssistantLine("", `{"type":"text","text":"MID"}`) + claudeFailedLine, turnOutcomeFailed, false},
		{"claude Read", "claude", claude + claudeTool("Read") + claudeFailedLine, turnOutcomeFailed, false},
		{"claude question", "claude", claude + claudeTool("AskUserQuestion") + claudeFailedLine, turnOutcomeFailed, false},
		{"claude unknown block", "claude", claude + claudeAssistantLine("", `{"type":"brand_new"}`) + claudeFailedLine, turnOutcomeFailed, false},
		{"claude input queued", "claude", claude + claudeFailedLine + `{"type":"queue-operation","operation":"enqueue","content":"more"}` + "\n", turnOutcomeOpen, false},
		{"claude answered", "claude", claude + claudeAssistantLine("end_turn", `{"type":"text","text":"FINAL"}`), turnOutcomeComplete, false},
		{"antigravity", "agy", "{}\n", turnOutcomeUnknown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "log.jsonl")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			got := proveTurn(path, tc.format, "t1")
			if got.Outcome != tc.outcome || got.failedBeforeWork() != tc.safe {
				t.Fatalf("proof = %+v, safe %v; want outcome %q, safe %v", got, got.failedBeforeWork(), tc.outcome, tc.safe)
			}
		})
	}
}

func TestTurnProofMatchesIdentity(t *testing.T) {
	good := turnProof{Version: turnProofVersion, Session: "s1", Trigger: "t1"}
	if !good.matches("s1", "t1") {
		t.Fatal("matching proof rejected")
	}
	for name, p := range map[string]turnProof{
		"old node":      {},
		"other version": {Version: turnProofVersion + 1, Session: "s1", Trigger: "t1"},
		"other session": {Version: turnProofVersion, Session: "s2", Trigger: "t1"},
		"other request": {Version: turnProofVersion, Session: "s1", Trigger: "t2"},
	} {
		if p.matches("s1", "t1") {
			t.Errorf("%s accepted", name)
		}
	}
}
