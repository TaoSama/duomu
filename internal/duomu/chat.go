package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// TranscriptLoc identifies a message or tool slot inside an agent JSONL log.
type TranscriptLoc struct {
	At   int64  `json:"at"`
	Part int    `json:"part,omitempty"`
	Slot string `json:"slot,omitempty"` // "" (body) | "tool_in" | "tool_out"
}

// codexCommentary is the phase of what Codex says on its way to an answer.
const codexCommentary = "commentary"

// codexFinal is the phase of its answer.
const codexFinal = "final_answer"

// Message is one entry of the conversation view that wraps an agent terminal.
type Message struct {
	Kind string `json:"kind"` // user | assistant | tool | ask | compaction | retry
	Text string `json:"text,omitempty"`
	Name string `json:"name,omitempty"`
	// ask: the agent's question to the human (Claude's AskUserQuestion, or
	// the Claude app's end-of-turn box); Options are its answers' labels,
	// Output the answer once given, Input a recap that came with it.
	Options []string `json:"options,omitempty"`
	Input   string   `json:"input,omitempty"`
	Output  string   `json:"output,omitempty"`
	Error   bool     `json:"error,omitempty"`
	// ToolDone records a tool result even when it carried no displayable output.
	ToolDone bool `json:"tool_done,omitempty"`
	// TurnMS: this message ends a turn that took this long, so the
	// steps before it can fold away once the turn is done.
	TurnMS      int64          `json:"turn_ms,omitempty"`
	TurnDone    bool           `json:"turn_done,omitempty"`
	Phase       string         `json:"phase,omitempty"` // codex message phase (e.g. "commentary", "final_answer")
	ToolFiles   []*TurnFile    `json:"tool_files,omitempty"`
	ToolFailure string         `json:"tool_failure,omitempty"`
	ToolAt      int64          `json:"tool_at,omitempty"`
	ToolEndAt   int64          `json:"tool_end_at,omitempty"`
	ToolRunning bool           `json:"tool_running,omitempty"`
	ToolStep    int            `json:"tool_step,omitempty"`
	TurnFiles   *turnSummary   `json:"turn_files,omitempty"`
	LoggedAt    int64          `json:"at,omitempty"`  // unix ms when the message was logged, if known
	Location    *TranscriptLoc `json:"loc,omitempty"` // byte offset + part inside the JSONL log
	toolEvent   bool
	turnFiles   []*TurnFile
	at          int64 // where in the log its line starts
	part        int   // sub-message index on the same JSONL line
	agyStep     int
	agyHasStep  bool
	wbHidden    bool // private Workbench turn or unknown leading fragment of a log
	compact     bool // synthetic context summary, not a new user turn
	keepFullOut bool
	fullOutput  string
}

// line parses one complete log line.
func (t *transcript) line(line []byte) bool {
	switch t.format {
	case "codex":
		return t.codexLine(line)
	case "agy":
		return t.agyLine(line)
	}
	return t.claudeLine(line)
}

func (t *transcript) view() []*Message {
	if len(t.msgs) > maxMessages {
		return t.msgs[len(t.msgs)-maxMessages:]
	}
	return t.msgs
}

// noise filters harness-injected text that isn't part of the human conversation.
func noise(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || strings.HasPrefix(s, "<") || strings.HasPrefix(s, "# AGENTS.md") ||
		strings.HasPrefix(s, "Caveat: ")
}

const (
	pastedOpenPrefix  = "<pasted_content"
	pastedClosePrefix = "</pasted_content"
)

// parsePastedTag checks whether s[i:] starts with prefix ("<pasted_content" or
// "</pasted_content") followed by ">" or whitespace and a closing ">" on the
// same line without an intervening "<".
func parsePastedTag(s string, i int, prefix string) (attrs string, end int, ok bool) {
	if !strings.HasPrefix(s[i:], prefix) {
		return "", 0, false
	}
	after := i + len(prefix)
	if after >= len(s) {
		return "", 0, false
	}
	c := s[after]
	if c != '>' && c != ' ' && c != '\t' {
		return "", 0, false
	}
	rel := strings.IndexAny(s[after:], "><\r\n")
	if rel < 0 || s[after+rel] != '>' {
		return "", 0, false
	}
	return strings.TrimSpace(s[after : after+rel]), after + rel + 1, true
}

func findPastedClose(s string, start int, openAttrs string) (closeStart, closeEnd int, ok bool) {
	if openAttrs != "" {
		depth := 0
		for i := start; i < len(s); {
			rel := strings.IndexByte(s[i:], '<')
			if rel < 0 {
				break
			}
			i += rel
			if attrs, end, matched := parsePastedTag(s, i, pastedOpenPrefix); matched {
				if attrs == openAttrs {
					depth++
				}
				i = end
				continue
			}
			if attrs, end, matched := parsePastedTag(s, i, pastedClosePrefix); matched {
				if attrs == openAttrs {
					if depth == 0 {
						return i, end, true
					}
					depth--
				}
				i = end
				continue
			}
			i++
		}
	}
	depth := 0
	for i := start; i < len(s); {
		rel := strings.IndexByte(s[i:], '<')
		if rel < 0 {
			break
		}
		i += rel
		if _, end, matched := parsePastedTag(s, i, pastedOpenPrefix); matched {
			depth++
			i = end
			continue
		}
		if attrs, end, matched := parsePastedTag(s, i, pastedClosePrefix); matched {
			if depth == 0 {
				if attrs == "" {
					return i, end, true
				}
			} else {
				depth--
			}
			i = end
			continue
		}
		i++
	}
	return 0, 0, false
}

func stripOneOuterNewline(s string) string {
	if strings.HasPrefix(s, "\r\n") {
		s = s[2:]
	} else if strings.HasPrefix(s, "\n") {
		s = s[1:]
	}
	if strings.HasSuffix(s, "\r\n") {
		s = s[:len(s)-2]
	} else if strings.HasSuffix(s, "\n") {
		s = s[:len(s)-1]
	}
	return s
}

// unwrapPastedContent strips Claude Code's <pasted_content ...>...</pasted_content ...>
// wrappers while leaving unrelated XML/system tags intact for noise().
func unwrapPastedContent(s string) string {
	return unwrapPastedContentDepth(s, 0)
}

func unwrapPastedContentDepth(s string, depth int) string {
	if depth >= 16 || !strings.Contains(s, pastedOpenPrefix) {
		return s
	}
	var b strings.Builder
	pos := 0
	changed := false
	for pos < len(s) {
		rel := strings.Index(s[pos:], pastedOpenPrefix)
		if rel < 0 {
			if changed {
				b.WriteString(s[pos:])
			}
			break
		}
		tagStart := pos + rel
		attrs, openEnd, ok := parsePastedTag(s, tagStart, pastedOpenPrefix)
		if !ok {
			if changed {
				b.WriteString(s[pos : tagStart+len(pastedOpenPrefix)])
			}
			pos = tagStart + len(pastedOpenPrefix)
			continue
		}
		closeStart, closeEnd, ok := findPastedClose(s, openEnd, attrs)
		if !ok {
			if changed {
				b.WriteString(s[pos:openEnd])
			}
			pos = openEnd
			continue
		}
		if !changed {
			b.Grow(len(s))
			b.WriteString(s[:tagStart])
			changed = true
		} else {
			b.WriteString(s[pos:tagStart])
		}
		inner := stripOneOuterNewline(s[openEnd:closeStart])
		b.WriteString(unwrapPastedContentDepth(inner, depth+1))
		pos = closeEnd
	}
	if !changed {
		return s
	}
	return strings.Trim(b.String(), "\r\n")
}

// Claude Code can log a continuation summary without isCompactSummary.
func isClaudeCompactContinuation(s string) bool {
	const prefix = "this session is being continued from a previous conversation that ran out of context"
	s = strings.TrimSpace(s)
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func toolSummary(name string, raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		var s string
		if json.Unmarshal(raw, &s) == nil && json.Unmarshal([]byte(s), &m) != nil {
			return clip(s, maxInput)
		}
	}
	for _, k := range []string{"command", "cmd", "CommandLine", "file_path", "path", "Path", "AbsolutePath", "TargetFile", "pattern", "Query", "query", "url", "Url", "description", "prompt"} {
		switch v := m[k].(type) {
		case string:
			// agy encodes argument values as JSON strings ("\"ls -la\"").
			var inner string
			if json.Unmarshal([]byte(v), &inner) == nil {
				v = inner
			}
			return clip(v, maxInput)
		case []any:
			parts := make([]string, 0, len(v))
			for _, p := range v {
				if s, ok := p.(string); ok {
					parts = append(parts, s)
				}
			}
			return clip(strings.Join(parts, " "), maxInput)
		}
	}
	b, _ := json.Marshal(m)
	return clip(string(b), maxInput)
}

// textOf flattens string-or-blocks content into plain text.
func textOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &blocks)
	var b strings.Builder
	for _, bl := range blocks {
		if bl.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(bl.Text)
		} else if bl.Type == "image" {
			b.WriteString("[image]")
		}
	}
	return b.String()
}

// claudeTurnOver: a stop for a tool or a pause has more to come.
func claudeTurnOver(reason string) bool {
	return reason != "" && reason != "tool_use" && reason != "pause_turn"
}

func (t *transcript) claudeLine(line []byte) bool {
	var e struct {
		Type             string          `json:"type"`
		Operation        string          `json:"operation"`
		CommandUUID      string          `json:"commandUuid"`
		Content          json.RawMessage `json:"content"`
		Cwd              string          `json:"cwd"`
		Timestamp        string          `json:"timestamp"`
		ToolUseResult    json.RawMessage `json:"toolUseResult"`
		Subtype          string          `json:"subtype"`
		DurationMS       int64           `json:"durationMs"`
		IsMeta           bool            `json:"isMeta"`
		Sidechain        bool            `json:"isSidechain"`
		APIError         bool            `json:"isApiErrorMessage"`
		IsCompactSummary bool            `json:"isCompactSummary"`
		Message          struct {
			StopReason string          `json:"stop_reason"`
			ID         string          `json:"id"`
			Content    json.RawMessage `json:"content"`
		} `json:"message"`
		Origin *struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
			Body string `json:"body"`
		} `json:"origin"`
		Attachment *struct {
			Type   string          `json:"type"`
			Prompt json.RawMessage `json:"prompt"`
			Origin *struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"origin"`
		} `json:"attachment"`
	}
	if err := json.Unmarshal(line, &e); err != nil {
		t.unknownAction = true
		return false
	}
	if e.Sidechain {
		return false
	}
	if e.Type == "queue-operation" {
		t.updateClaudeQueue(e.Operation, e.CommandUUID, hideConvPriorWorkNote(promptText(e.Content)))
		return false // Live queue entries do not enter transcript history.
	}
	t.setTurnCwd(e.Cwd)
	if e.Type == "system" && e.Subtype == "turn_duration" {
		if t.replyLast && t.claudeReason == "" {
			t.replyTurn = turnUnmarked
		} else if claudeTurnOver(t.claudeReason) {
			t.cutReply() // it stopped without saying anything more
		}
		return t.endTurn(e.DurationMS)
	}
	// What the human typed while the agent was busy is logged as a queued
	// command once the agent takes it, not as a user line.
	if a := e.Attachment; e.Type == "attachment" && a != nil && a.Type == "queued_command" {
		kind := ""
		if a.Origin != nil {
			kind = a.Origin.Kind
		}
		text := promptText(a.Prompt)
		if body, ok := collieBody(text); ok {
			text, kind = body, "human"
		}
		if kind != "human" || strings.TrimSpace(text) == "" || noise(text) {
			return false
		}
		t.add(&Message{Kind: "user", Text: strings.TrimSpace(text), LoggedAt: timestampMillis(e.Timestamp)})
		t.lastID = ""
		return true
	}
	// Synthetic errors can contain provider diagnostics, never a reply.
	if e.Type == "assistant" && !e.IsMeta {
		switch {
		case e.Message.StopReason == "refusal" || e.Message.StopReason == "content_filter":
			t.claudeStop, t.turnReply = turnRefused, nil
		case e.APIError:
			t.claudeStop, t.turnReply = turnCut, nil
		default:
			t.claudeStop = turnUnmarked
		}
		t.claudeReason = e.Message.StopReason
		if e.APIError && t.claudeStop != turnRefused {
			return false
		}
	}
	if len(e.Message.Content) == 0 {
		return false
	}
	if e.Type == "user" && e.IsCompactSummary {
		if text := unwrapPastedContent(textOf(e.Message.Content)); !noise(text) {
			return t.addClaudeUser(text, true, timestampMillis(e.Timestamp))
		}
		return false
	}
	if e.IsMeta {
		// A message Duomu delivered through the peer inbox is logged as meta; it is the human's.
		if e.Type != "user" || e.Origin == nil || e.Origin.Kind != "peer" || (e.Origin.Name != "Duomu" && e.Origin.Name != "Collie") {
			return false
		}
		body := stripPeerHead(e.Origin.Body)
		if body == "" {
			return false
		}
		t.add(&Message{Kind: "user", Text: body, LoggedAt: timestampMillis(e.Timestamp)})
		t.lastID = ""
		return true
	}
	switch e.Type {
	case "user":
		var s string
		if json.Unmarshal(e.Message.Content, &s) == nil {
			s = unwrapPastedContent(s)
			if body, ok := collieBody(s); ok {
				s = body // a message Duomu delivered through the peer inbox
			}
			if noise(s) {
				return false
			}
			return t.addClaudeUser(s, false, timestampMillis(e.Timestamp))
		}
		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
			Source    imageSource     `json:"source"`
		}
		json.Unmarshal(e.Message.Content, &blocks)
		changed := false
		var text []string
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				if m := t.tools[b.ToolUseID]; m != nil {
					m.ToolEndAt = timestampMillis(e.Timestamp)
					m.finishClaudeTurnTool(textOf(b.Content), b.IsError, e.ToolUseResult, len(blocks) == 1)
					changed = true
				}
			case "text":
				if bt := unwrapPastedContent(b.Text); !noise(bt) {
					text = append(text, bt)
				}
			case "image":
				text = append(text, imageToken(b.Source))
			}
		}
		if len(text) > 0 {
			return t.addClaudeUser(strings.Join(text, "\n"), false, timestampMillis(e.Timestamp))
		}
		return changed
	case "assistant":
		var blocks []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(e.Message.Content, &blocks); err != nil {
			t.unknownAction = true
			return false
		}
		changed := false
		msgTime := timestampMillis(e.Timestamp)
		for _, b := range blocks {
			switch b.Type {
			case "thinking", "redacted_thinking":
				continue
			case "text":
				if t.claudeStop == turnRefused {
					continue
				}
				if strings.TrimSpace(b.Text) == "" {
					continue
				}
				// Claude Code streams one API message as several entries; merge them.
				if n := len(t.msgs); n > 0 && t.lastID == e.Message.ID && t.msgs[n-1].Kind == "assistant" {
					t.msgs[n-1].Text += "\n\n" + b.Text
					if t.msgs[n-1].LoggedAt == 0 {
						t.msgs[n-1].LoggedAt = msgTime
					}
				} else {
					t.add(&Message{Kind: "assistant", Text: b.Text, LoggedAt: msgTime})
				}
				if claudeTurnOver(t.claudeReason) {
					t.replyTurn = turnUnmarked
				}
				changed = true
			case "tool_use":
				if m := askOf(b.Name, b.Input); m != nil {
					if m.Name == "AskUserQuestion" {
						t.tools[b.ID] = m // its result is the answer
					}
					t.add(m)
					changed = true
					continue
				}
				m := &Message{Kind: "tool", Name: b.Name, Input: toolSummary(b.Name, b.Input)}
				t.startTurnTool(m, b.Input, agyTime(e.Timestamp))
				t.tools[b.ID] = m
				t.add(m)
				changed = true
			default:
				t.unknownAction = true
			}
		}
		t.lastID = e.Message.ID
		return changed
	}
	return false
}

func (t *transcript) addClaudeUser(text string, markedCompact bool, msgTime int64) bool {
	if markedCompact || isClaudeCompactContinuation(text) {
		t.add(&Message{Kind: "compaction", Text: strings.TrimSpace(text), LoggedAt: msgTime, compact: true})
	} else {
		t.add(&Message{Kind: "user", Text: text, LoggedAt: msgTime})
	}
	t.lastID = ""
	return true
}

func (t *transcript) codexLine(line []byte) bool {
	var e struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Metadata  struct {
			CompactionOutput bool `json:"compaction_output"`
		} `json:"metadata"`
		Payload struct {
			Type       string          `json:"type"`
			Role       string          `json:"role"`
			Phase      string          `json:"phase"`
			Content    json.RawMessage `json:"content"`
			Name       string          `json:"name"`
			Arguments  json.RawMessage `json:"arguments"`
			Input      json.RawMessage `json:"input"`
			CallID     string          `json:"call_id"`
			Cwd        string          `json:"cwd"`
			Output     json.RawMessage `json:"output"`
			DurationMS int64           `json:"duration_ms"` // event_msg task_complete: how long the turn took
			LastReply  json.RawMessage `json:"last_agent_message"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &e) != nil {
		return false
	}
	p := e.Payload
	if e.Type == "session_meta" || e.Type == "turn_context" {
		t.setTurnCwd(p.Cwd)
	}
	if e.Type == "event_msg" && p.Type == "task_complete" {
		silent := string(p.LastReply) == "null" || string(p.LastReply) == `""`
		// Without a phase, only the last thing it did can be the answer.
		answered := t.replyLast || t.turnReply != nil && t.turnReply.Phase == codexFinal
		if answered && !silent {
			t.replyTurn = turnUnmarked
		} else if silent || t.turnReply == nil {
			t.cutReply() // compacting after an answer also ends a turn without one
		}
		return t.endTurn(p.DurationMS)
	}
	if e.Type != "response_item" {
		if e.Type == "event_msg" && (p.Type == "exec_command_end" || p.Type == "patch_apply_end") {
			return t.codexToolEvent(line)
		}
		return false
	}
	switch p.Type {
	case "message":
		if p.Role != "user" && p.Role != "assistant" {
			return false
		}
		var blocks []struct {
			Text string `json:"text"`
		}
		json.Unmarshal(p.Content, &blocks)
		var parts []string
		for _, b := range blocks {
			if p.Role == "assistant" || !noise(b.Text) {
				if strings.TrimSpace(b.Text) != "" {
					parts = append(parts, b.Text)
				}
			}
		}
		if len(parts) == 0 {
			return false
		}
		kind := p.Role
		if e.Metadata.CompactionOutput {
			kind = "compaction"
		}
		phase := ""
		if kind == "assistant" {
			phase = p.Phase
		}
		t.add(&Message{Kind: kind, Text: strings.Join(parts, "\n\n"), Phase: phase, LoggedAt: timestampMillis(e.Timestamp), compact: e.Metadata.CompactionOutput})
		return true
	case "function_call", "custom_tool_call", "local_shell_call":
		args := p.Arguments
		if len(args) == 0 {
			args = p.Input
		}
		m := &Message{Kind: "tool", Name: p.Name, Input: toolSummary(p.Name, args), compact: e.Metadata.CompactionOutput}
		if m.Name == "" {
			m.Name = "shell"
		}
		t.startTurnTool(m, args, agyTime(e.Timestamp))
		if m.Name == "apply_patch" {
			m.Input = turnPatchInput(m.turnFiles)
		}
		t.tools[p.CallID] = m
		t.add(m)
		return true
	case "function_call_output", "custom_tool_call_output":
		if m := t.tools[p.CallID]; m != nil {
			output, failure, running := codexTurnOutput(m.Name, p.Output)
			if !running && m.ToolEndAt == 0 {
				m.ToolEndAt = timestampMillis(e.Timestamp)
			}
			if m.toolEvent {
				if m.Output == "" && output != "" {
					m.Output = clip(output, maxOutput)
					if m.keepFullOut && m.fullOutput == "" {
						m.fullOutput = strings.TrimRight(output, "\r\n")
					}
					return true
				}
				return false
			}
			if running {
				m.Output = clip(output, maxOutput)
				if m.keepFullOut {
					m.fullOutput = strings.TrimRight(output, "\r\n")
				}
				m.ToolRunning = true
			} else {
				m.ToolRunning = false
				m.finishTurnTool(output, false, failure)
			}
			return true
		}
	}
	return false
}

// endTurn marks the last message of a finished turn with how long it took.
func (t *transcript) endTurn(ms int64) bool {
	n := len(t.msgs)
	if n == 0 || t.msgs[n-1].Kind == "user" || t.msgs[n-1].Kind == "compaction" || t.msgs[n-1].Kind == "retry" {
		return false
	}
	if !t.msgs[n-1].TurnDone {
		t.msgs[n-1].TurnFiles = t.completedTurnFiles()
	}
	t.msgs[n-1].TurnDone = true
	t.msgs[n-1].TurnMS = max(ms, t.msgs[n-1].TurnMS)
	return true
}

func (t *transcript) finishAgyTurn(at time.Time) {
	var ms int64
	if !t.asked.IsZero() && at.After(t.asked) {
		ms = at.Sub(t.asked).Milliseconds()
	}
	t.endTurn(ms)
	t.asked = time.Time{}
}

func timestampMillis(s string) int64 {
	at := agyTime(s)
	if at.IsZero() {
		return 0
	}
	return at.UnixMilli()
}

// agyTime reads a step's created_at; zero when it is missing or unreadable,
// which leaves the turn without a time.
func agyTime(s string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return at
}

var agyRequestRe = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)

func (t *transcript) addAgyError(content string, at time.Time) bool {
	if strings.TrimSpace(content) == "" {
		return false
	}
	if len(t.pending) > 0 {
		m := t.pending[0]
		t.pending = t.pending[1:]
		if !at.IsZero() {
			m.ToolEndAt = at.UnixMilli()
		}
		m.finishTurnTool(agyOutput(content), true, "")
		// A terminal quota error closes the turn once every in-flight tool has
		// settled; other attempt errors keep the turn open for a retry.
		if quotaReachedRe.MatchString(content) && len(t.pending) == 0 {
			t.finishAgyTurn(at)
			t.cutReply()
		}
		return true
	}
	t.add(&Message{Kind: "assistant", Text: "⚠ " + content, Error: true})
	if quotaReachedRe.MatchString(content) {
		t.finishAgyTurn(at)
		t.cutReply()
	}
	return true
}

// agyLine parses Antigravity CLI's brain/<id>/.system_generated/logs/transcript.jsonl.
func (t *transcript) agyLine(line []byte) bool {
	var e struct {
		Type      string `json:"type"`
		Source    string `json:"source"`
		StepIndex *int   `json:"step_index"`
		Status    string `json:"status"`
		Content   string `json:"content"`
		Error     string `json:"error"`
		CreatedAt string `json:"created_at"`
		ToolCalls []struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal(line, &e) != nil {
		return false
	}
	t.agyLineHasStep = false
	if e.StepIndex != nil {
		if _, mirrored := t.agyErrorSteps[*e.StepIndex]; mirrored && e.Type == "ERROR_MESSAGE" {
			return false
		}
		if !t.agyHasStep {
			t.agyDBNextStep = *e.StepIndex
		}
		t.agyHasStep = true
		t.agyStep = max(t.agyStep, *e.StepIndex)
		t.agyLineStep, t.agyLineHasStep = *e.StepIndex, true
	}
	switch e.Type {
	case "USER_INPUT":
		text := e.Content
		if m := agyRequestRe.FindStringSubmatch(text); m != nil {
			text = m[1]
		} else if noise(text) {
			return false
		}
		if strings.TrimSpace(text) == "" {
			return false
		}
		t.add(&Message{Kind: "user", Text: text, LoggedAt: timestampMillis(e.CreatedAt)})
		t.asked = agyTime(e.CreatedAt)
		return true
	case "PLANNER_RESPONSE":
		changed := false
		if strings.TrimSpace(e.Content) != "" {
			t.add(&Message{Kind: "assistant", Text: e.Content, LoggedAt: timestampMillis(e.CreatedAt)})
			changed = true
			// An answer that calls no tools ends the turn.
			if len(e.ToolCalls) == 0 {
				t.finishAgyTurn(agyTime(e.CreatedAt))
				if e.Status == "" || e.Status == "DONE" {
					t.replyTurn = turnUnmarked
				}
			}
		} else if len(e.ToolCalls) == 0 && e.Status != "ERROR" {
			t.cutReply()
		}
		for _, c := range e.ToolCalls {
			m := &Message{Kind: "tool", Name: c.Name, Input: agyToolSummary(c.Args)}
			t.startTurnTool(m, c.Args, agyTime(e.CreatedAt))
			t.add(m)
			t.pending = append(t.pending, m)
			changed = true
		}
		return changed
	case "GENERIC":
		if len(t.pending) == 0 {
			return false
		}
		m := t.pending[0]
		t.pending = t.pending[1:]
		m.ToolEndAt = timestampMillis(e.CreatedAt)
		output := agyOutput(e.Content)
		m.finishTurnTool(output, false, agyTurnFailure(m.Name, output))
		return true
	case "ERROR_MESSAGE":
		content := e.Content
		if strings.TrimSpace(content) == "" {
			content = e.Error
		}
		changed := t.addAgyError(content, agyTime(e.CreatedAt))
		if changed && t.includeAgyStepErrors && e.StepIndex != nil {
			if t.agyErrorSteps == nil {
				t.agyErrorSteps = map[int]struct{}{}
			}
			t.agyErrorSteps[*e.StepIndex] = struct{}{}
		}
		return changed
	}
	return false
}

func agyToolSummary(raw json.RawMessage) string {
	var m map[string]string
	if json.Unmarshal(raw, &m) == nil {
		if s, ok := m["toolSummary"]; ok {
			var inner string
			if json.Unmarshal([]byte(s), &inner) == nil && inner != "" {
				// prefer the concrete command/path, fall back to the summary
				if c := toolSummary("", raw); c != "" && !strings.HasPrefix(c, "{") {
					return c
				}
				return clip(inner, maxInput)
			}
		}
	}
	return toolSummary("", raw)
}

// agyOutput drops agy's timing preamble from a tool result.
func agyOutput(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := lines[:0]
	for _, l := range lines {
		if strings.HasPrefix(l, "Created At:") || strings.HasPrefix(l, "Completed At:") {
			continue
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// ---------------------------------------------------------------- locating

type agentSession struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type agentDetail struct {
	Agent                 *string       `json:"agent"`
	PaneID                string        `json:"pane_id"`
	WorkspaceID           string        `json:"workspace_id"`
	Name                  string        `json:"name"`
	Status                string        `json:"agent_status"`
	Cwd                   *string       `json:"cwd"`
	Session               *agentSession `json:"agent_session"`
	TerminalTitle         string        `json:"terminal_title"`
	TerminalTitleStripped string        `json:"terminal_title_stripped"`
}

// chatTargetEvery is how often a chat stream reads the pane's process group.
const chatTargetEvery = 2 * time.Second

// chatTarget is what a write from this conversation view names as its target
// (pane_guard.go): the agent and session shown, and the process running
// them. It keeps herdr's label even when the agent's process is gone, so a
// message typed for the agent is refused rather than run by the shell. A
// failed process read is an error, so the caller keeps its last target.
func (s *Server) chatTarget(ctx context.Context, pane, kind string, a agentDetail) (paneTarget, error) {
	t := paneTarget{Kind: kind}
	if kind != "" {
		local, _ := split(pane)
		t.Session = s.paneSessionOf(ctx, local, Agent{
			Agent: a.Agent, Cwd: a.Cwd, Session: a.Session,
			TerminalTitle: cmp.Or(a.TerminalTitleStripped, a.TerminalTitle),
		})
	}
	var err error
	t.Gen, _, err = s.herdr.paneGen(ctx, pane)
	return t, err
}

// transcriptFor resolves (and caches) the transcript for the agent in a pane.
func (s *Server) transcriptFor(key, pane string, a agentDetail, cache map[string]*transcript) *transcript {
	return s.transcriptForContext(context.Background(), key, pane, a, cache)
}

func (s *Server) transcriptForContext(parent context.Context, key, pane string, a agentDetail, cache map[string]*transcript) *transcript {
	kind := deref(a.Agent)
	cwd := deref(a.Cwd)
	ordinary := cwd != "" && !s.isWorkbenchRouterDir(cwd)
	sessKind, value := "", ""
	if a.Session != nil {
		sessKind, value = a.Session.Kind, a.Session.Value
	}
	if kind == "agy" {
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		defer cancel()
		path, _ := s.agyPaneSession(ctx, pane, cwd, sessKind, value)
		ck := key + "|agy"
		path = transcriptPath(path, kind)
		if path == "" {
			delete(cache, ck)
			return nil
		}
		if tr := cache[ck]; tr != nil && tr.path == path {
			return tr
		}
		tr := newTranscript(path, kind)
		tr.ordinary = ordinary
		tr.setTurnCwd(cwd)
		cache[ck] = tr
		return tr
	}
	if kind == "codex" && value == "" {
		value = s.codexIDByTitle(cmp.Or(a.TerminalTitleStripped, a.TerminalTitle), cwd)
	}
	ck := key + "|" + kind + "|" + sessKind + ":" + value
	if tr := cache[ck]; tr != nil {
		if kind != "codex" || !compressedCodex(tr.path, kind) || !isFile(strings.TrimSuffix(tr.path, codexZstSuffix)) {
			return tr
		}
	}
	path, format := s.findTranscript(kind, sessKind, value, pane, cwd)
	if path == "" {
		return nil
	}
	tr := newTranscript(path, format)
	tr.ordinary = ordinary
	tr.setTurnCwd(cwd)
	cache[ck] = tr
	return tr
}

func (s *Server) findTranscript(kind, sessKind, value, pane, cwd string) (path, format string) {
	format = kind
	if kind != "codex" && kind != "agy" {
		format = "claude"
	}
	if sessKind == "path" {
		if format == "codex" {
			return codexRollout(strings.TrimSuffix(value, codexZstSuffix)), format
		}
		if isFile(value) {
			return value, format
		}
		return "", ""
	}
	if strings.ContainsAny(value, "/*?[") {
		return "", ""
	}
	switch kind {
	case "claude":
		if p := claudeSessionLog(claudeRoot(s.home), value); p != "" {
			return p, format
		}
		for _, root := range s.claudeAliasRoots() {
			if p := claudeSessionLog(root, value); p != "" {
				return p, format
			}
		}
		return "", format
	case "codex":
		return codexSessionLogInRoots(s.codexRoots(), value), format
	case "agy":
		if value != "" {
			return s.agyLog(value), "agy"
		}
		if pane != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			path, _ := s.agyPaneSession(ctx, pane, cwd, "", "")
			return path, "agy"
		}
	}
	return "", ""
}

func isFile(p string) bool { fi, err := os.Stat(p); return err == nil && fi.Mode().IsRegular() }

// ---------------------------------------------------------------- approvals

type Choice struct {
	Label   string   `json:"label"`
	Keys    []string `json:"keys,omitempty"`
	Text    string   `json:"text,omitempty"`
	Desc    string   `json:"desc,omitempty"` // a line under the option that explains it
	Current bool     `json:"current,omitempty"`
	Family  string   `json:"family,omitempty"` // Duomu-managed grant; submit this choice as allow-once
	Reject  bool     `json:"reject,omitempty"` // the one option a folded dialog can take without its hidden rows
	raw     string   // verbatim screen lines for this option (cursor stripped), used in askSig
}

type Approval struct {
	Title           string           `json:"title"`
	TerminalOnly    bool             `json:"terminal_only,omitempty"`
	Truncated       bool             `json:"truncated,omitempty"` // part of the dialog is missing
	AuthCLI         string           `json:"auth_cli,omitempty"`
	Question        string           `json:"question"`
	Choices         []Choice         `json:"choices"`
	Hint            string           `json:"hint,omitempty"`
	Screen          string           `json:"screen"`
	Mark            *approvalMark    `json:"mark,omitempty"`
	Origin          *Quote           `json:"origin,omitempty"`
	CommandBoundary string           `json:"command_boundary,omitempty"`
	MessagePreview  *OutboundPreview `json:"message_preview,omitempty"`
	foldedScreen    string           // Claude hid part of what it asks: its visible rows, or the notice shown instead of the command
	paneKind        string           // CLI observed before this screen was read
	loginProxyError bool             // the full screen shows a proxy failure
	after           int              // lines of other text below the menu
	cursors         int              // options marked with a selection cursor
	width           int              // widest line on the captured screen, in terminal cells
	// idleBelow: the input box is under the menu, so the agent printed it.
	idleBelow bool
}

var (
	// A numbered option can be as long as the line: Codex's update prompt
	// spells out the install command. The numbering rules in parseApproval
	// and screenAsks tell a menu from a printed list, not the length.
	numberedRe            = regexp.MustCompile(`^\s*([❯›>▸●➜→]\s*)?(\d)[.)]\s+(.+?)\s*$`)
	cursorRe              = regexp.MustCompile(`^\s*[❯›>▸●➜→]\s+(.{1,90}?)\s*$`)
	hintRe                = regexp.MustCompile(`(?i)((enter|esc|tab)\b|↑|↓).*(confirm|cancel|select|navigate|continue|back|skip|close|review|amend|dismiss|submit)`)
	idleRe                = regexp.MustCompile(`(?i)^\s*[❯›>]\s*$|\?\s*for shortcuts\b|\bshift\+tab to cycle\b|⏎\s*send\b`)
	frameRe               = regexp.MustCompile(`^[\s│┃|╭╮╰╯─━═┌┐└┘╌┄┈]*$`)
	ruleRe                = regexp.MustCompile(`[─━═]{12,}`)
	titledRuleEdgeRe      = regexp.MustCompile(`^\s*[╭┌├]?[─━═]+\s*(.+?)\s*[─━═]+[╮┐┤]?\s*$`)
	titledRuleLeftRe      = regexp.MustCompile(`^\s*[╭┌├]?[─━═]{12,}\s+(\S.*)$`)
	titledRuleRightRe     = regexp.MustCompile(`^\s*([^\s●⏺•○⎿❯›>$#/*\-][^(\[="'{}\n]{0,48}?)\s+[─━═]{12,}[╮┐┤]?\s*$`)
	approvalTabLineRe     = regexp.MustCompile(`^\s*(?:(?:←\s*)?[☐☒]\s|←\s*✔\s|✔\s+Submit(?:\s|$)|✔\s+.*[☐☒✔]\s)`)
	approvalToolLeadRe    = regexp.MustCompile(`^\s*[●⏺]\s+(?:[A-Z][A-Za-z0-9 _.-]{0,40}\(|(?:Stop\s+Task|Monitor|Read|Explored|Edited|Wrote|Created|Deleted|Ran|Searched|Listed|Updated|Called|Fetched|Checked|Bash|Task|Agent|Skill|Grep|Glob|Edit|Write|WebFetch|WebSearch|NotebookEdit|TodoWrite|Subagent)\b)`)
	approvalToolSummaryRe = regexp.MustCompile(`(?i)^\s*(?:[●⏺•]\s+)?(?:Read|Explored|Edited|Wrote|Created|Deleted|Ran|Searched|Listed|Updated|Checked|Fetched)\s+\d+\s+(?:files?|commands?|matches?|patterns?|lines?|tools?|tasks?|searches?)\b`)
	approvalToolExpandRe  = regexp.MustCompile(`(?i)\(ctrl\+o\s+to\s+expand\)\s*$`)
	approvalHeadingRe     = regexp.MustCompile(`^\s{0,4}(?:Would you like to (?:run|make|grant)\b|Do you want to approve\b|(?:✨\s*)?Update available\b|Requesting permission for:|Allow (?:network access|access to)\b|Folder access\s*$|Bash command\s*$)`) // how a dialog drawn without a rule above it begins
	approvalToolResultRe  = regexp.MustCompile(`^\s*⎿`)
	// approvalRunningBarRe matches Antigravity's live run footer. It combines
	// "esc to cancel" with the running subagent count; a real dialog hint never
	// reports subagents, so the bar must not populate Approval.Hint.
	approvalRunningBarRe = regexp.MustCompile(`(?i)subagent\(s\)|\d+\s+subagents?\b`)
)

type approvalRule struct {
	idx   int
	title string
}

func approvalRuleTitle(line string) (string, bool) {
	count := 0
	for _, r := range line {
		if r == '─' || r == '━' || r == '═' {
			count++
		}
	}
	if count < 12 {
		return "", false
	}
	for _, re := range []*regexp.Regexp{titledRuleEdgeRe, titledRuleLeftRe, titledRuleRightRe} {
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		title := strings.TrimSpace(strings.Trim(m[1], "─━═╭╮╰╯┌┐└┘├┤│┃ "))
		if title != "" && cells(title) <= 80 {
			return title, true
		}
	}
	return "", false
}

func approvalIndent(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

func isApprovalToolOutputLine(line string) bool {
	return approvalToolResultRe.MatchString(line) ||
		approvalToolLeadRe.MatchString(line) ||
		approvalToolSummaryRe.MatchString(line) ||
		approvalToolExpandRe.MatchString(line)
}

// approvalQuestion keeps the current dialog bounded by its nearest upper rule.
// Rules inside or below the options are never candidates for that boundary.
// Without a boundary only the last lines are kept, and complete is false
// unless that is the whole screen, starting at the margin: an indented first
// row is the middle of a dialog whose top scrolled away.
func approvalQuestion(lines []string, rules []approvalRule, limit int, scoped, explicitBoundary bool) (question string, complete bool) {
	limit = max(0, min(limit, len(lines)))
	from := 0
	if !scoped {
		from = max(0, limit-18)
	}
	ruleTitle := ""
	bounded := scoped
	for i := len(rules) - 1; i >= 0; i-- {
		rule := rules[i]
		if rule.idx > limit {
			continue
		}
		// A titleless separator or box edge with no text between it and the
		// options is the dialog's lower edge: the question lies above it. Skip
		// it and keep looking for the real upper boundary instead of returning
		// an empty question.
		if rule.title == "" && len(trimBlank(lines[rule.idx:limit])) == 0 {
			continue
		}
		from = rule.idx
		ruleTitle = rule.title
		bounded = true
		break
	}

	foundBoundary := explicitBoundary
	if !foundBoundary && ruleTitle == "" {
		for i := limit - 1; i >= from; i-- {
			if !isApprovalToolOutputLine(lines[i]) {
				continue
			}
			cut := i + 1
			if approvalToolResultRe.MatchString(lines[i]) {
				resultIndent := approvalIndent(lines[i])
				for cut < limit && strings.TrimSpace(lines[cut]) != "" &&
					!approvalTabLineRe.MatchString(lines[cut]) &&
					!approvalEndsWithQuestion(strings.TrimSpace(lines[cut])) &&
					approvalIndent(lines[cut]) > resultIndent &&
					len(trimBlank(lines[cut+1:limit])) > 0 {
					cut++
				}
			}
			if len(trimBlank(lines[cut:limit])) > 0 {
				from = cut
				ruleTitle = ""
				foundBoundary = true
			}
			break
		}
	}

	complete = bounded || foundBoundary || from == 0 && len(lines) > 0 && approvalIndent(lines[0]) < 2
	body := trimBlank(lines[from:limit])
	if ruleTitle == "" {
		return strings.Join(body, "\n"), complete
	}
	if len(body) == 0 {
		return ruleTitle, complete
	}
	if strings.EqualFold(strings.TrimSpace(body[0]), ruleTitle) || approvalTabLineRe.MatchString(body[0]) {
		return strings.Join(body, "\n"), complete
	}
	minIndent := -1
	for _, line := range body {
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := approvalIndent(line)
		if minIndent < 0 || indent < minIndent {
			minIndent = indent
		}
	}
	body = append([]string{strings.Repeat(" ", max(0, minIndent)) + ruleTitle, ""}, body...)
	return strings.Join(body, "\n"), complete
}

// moveKeys builds the arrow+Enter keystrokes from cur to target idx.
func moveKeys(cur, idx int) []string {
	var keys []string
	for d := cur; d < idx; d++ {
		keys = append(keys, "down")
	}
	for d := cur; d > idx; d-- {
		keys = append(keys, "up")
	}
	return append(keys, "enter")
}

// parseApproval turns the bottom of a blocked agent's screen into a question
// and a set of choices. Menus with a cursor ("❯ 1. Yes" / "› 1. Trust and
// continue" / "❯ Yes") answer by moving the cursor and pressing Enter (Codex's
// numbered Folder access menu does not confirm on a bare digit); cursorless
// numbered menus answer with the digit.
func parseApproval(screen string) Approval {
	// Blank and frame lines become paragraph breaks (""), so the card can
	// reflow the dialog's text; a long rule marks where the dialog begins.
	var lines []string
	var rules []approvalRule
	var dashes []int // where the lines Claude draws around a command are
	width := 0
	for _, l := range strings.Split(screen, "\n") {
		width = max(width, cells(strings.TrimRight(l, " ")))
		l = strings.TrimRight(strings.Trim(strings.TrimRight(l, " "), "│┃"), " ")
		if frameRe.MatchString(l) {
			// Indented like the dialog's text, it is part of the text.
			if ruleRe.MatchString(l) && approvalIndent(l) < 2 {
				rules = append(rules, approvalRule{idx: len(lines)})
			}
			if strings.Contains(l, "╌╌╌") {
				dashes = append(dashes, len(lines))
			}
			if len(lines) > 0 && lines[len(lines)-1] != "" {
				lines = append(lines, "")
			}
			continue
		}
		if title, ok := approvalRuleTitle(l); ok {
			rules = append(rules, approvalRule{idx: len(lines), title: title})
			if len(lines) > 0 && lines[len(lines)-1] != "" {
				lines = append(lines, "")
			}
			continue
		}
		lines = append(lines, l)
	}
	a := Approval{Screen: strings.Join(tailSlice(lines, 18), "\n"), width: width}
	allLines := lines
	lines, rules, scoped, explicitBoundary := approvalDialogScope(lines, rules)

	// Find the menu block: the last run of numbered or cursor-style options.
	// Tool/subagent status rows (e.g. Antigravity's "● Agent(...)" lines) can
	// carry the same ● cursor glyph and must never anchor a menu.
	end := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if (numberedRe.MatchString(lines[i]) || cursorRe.MatchString(lines[i])) &&
			!isApprovalToolOutputLine(lines[i]) {
			end = i
			break
		}
		if isStandaloneApprovalHintLine(lines[i]) && a.Hint == "" {
			a.Hint = strings.TrimSpace(lines[i])
		}
	}
	if end < 0 {
		a.Question = approvalQuestionTail(lines)
		return a
	}
	start := end
	numbered := numberedRe.MatchString(lines[end])
	wrapped := func(i int) bool {
		line := lines[i]
		if strings.TrimSpace(line) == "" || numberedRe.MatchString(line) {
			return false
		}
		// Some terminals wrap options flush left. A word or wide rune that would
		// not have fit on the preceding line can continue the option there.
		return approvalIndent(line) >= 4 ||
			i > 0 && wrappedFromPrevLine(lines[i-1], line, width)
	}
	digit := func(l string) int {
		if m := numberedRe.FindStringSubmatch(l); m != nil {
			return int(m[2][0] - '0')
		}
		return -1
	}
	first := digit(lines[end]) // the lowest option number found so far
	for start > 0 {
		prev := lines[start-1]
		// Options count down by one; a wrapped line above option 1 is the
		// question, and a gap in the numbers is a different list.
		if numbered && numberedRe.MatchString(prev) {
			if d := digit(prev); d == first-1 {
				first = d
				start--
				continue
			}
			break
		}
		if numbered && first > 1 && wrapped(start-1) {
			start--
			continue
		}
		// Claude's question box sets its last options apart with a rule
		// ("4. Type something." ── "5. Chat about this"): one menu if the
		// numbers carry on across the break.
		if numbered && prev == "" && start >= 2 {
			j := start - 2
			for j > 0 && wrapped(j) {
				j--
			}
			if d := digit(lines[j]); d >= 0 && d == first-1 {
				start--
				continue
			}
		}
		// cursor menus: siblings are indented plain lines next to the ❯ line.
		// Tool/subagent rows are status output, not sibling options.
		if !numbered && strings.TrimSpace(prev) != "" && !isApprovalToolOutputLine(prev) &&
			(cursorRe.MatchString(prev) || strings.HasPrefix(prev, "  ")) &&
			len(strings.TrimSpace(prev)) <= 90 &&
			!approvalEndsWithQuestion(strings.TrimSpace(prev)) &&
			!strings.HasSuffix(strings.TrimSpace(prev), ":") && !strings.HasSuffix(strings.TrimSpace(prev), "：") {
			start--
			continue
		}
		break
	}
	for numbered && start < end && !numberedRe.MatchString(lines[start]) {
		start++
	}
	// Cursor menus may continue below the ❯ line. Tool/subagent status rows
	// terminate the menu instead of becoming extra choices.
	for !numbered && end+1 < len(lines) && strings.HasPrefix(lines[end+1], "  ") && strings.TrimSpace(lines[end+1]) != "" &&
		!isStandaloneApprovalHintLine(lines[end+1]) && !idleRe.MatchString(lines[end+1]) &&
		!isApprovalToolOutputLine(lines[end+1]) {
		end++
	}
	lastNumbered, footerStart := end, end+1
	if numbered {
		// All visible rows above the menu, even when a rule cuts the question
		// shown on the card shorter.
		prefix := allLines[:len(allLines)-len(lines)+start]
		if marker, next, ok := claudeFoldedApproval(lines, start, end); ok {
			a.foldedScreen = strings.Join(trimBlank(prefix), "\n") + "\n" + marker
			footerStart = next
		} else {
			end = extendNumberedLastChoice(lines, end, width)
			footerStart = end + 1
			if claudeWithheldCommand(prefix, dashes) {
				// The rows above are the transcript, which keeps changing.
				a.foldedScreen = claudeWithheldNotice
			}
		}
	}
	multiSelect := false
	for _, l := range lines[footerStart:] {
		multiSelect = multiSelect || strings.Contains(l, " · space Toggle · ")
		if idleRe.MatchString(l) {
			a.idleBelow = true
		}
		if strings.TrimSpace(l) != "" && !isStandaloneApprovalHintLine(l) {
			a.after++
		}
	}
	if postMenu := approvalPostMenuStart(lines, footerStart, numbered); postMenu >= 0 {
		a.Question = approvalQuestionTail(lines[postMenu:])
		return a
	}

	cur := -1
	opts := lines[start : end+1]
	for i, l := range opts {
		if m := numberedRe.FindStringSubmatch(l); cursorRe.MatchString(l) || numbered && m != nil && m[1] != "" {
			cur = i
			a.cursors++
		}
	}
	curTextIndent := 0
	for i, l := range opts {
		if numbered {
			m := numberedRe.FindStringSubmatch(l)
			if m == nil {
				if n := len(a.Choices); n > 0 && start+i > lastNumbered {
					// Keep trailing continuation lines under the last option verbatim
					// in raw/Desc with relative indentation and line breaks instead of
					// guessing soft wraps: resizing asks for the choice again.
					c := &a.Choices[n-1]
					rawLine := strings.TrimRight(l, " ")
					c.raw += "\n" + rawLine
					rel := trimOptionBaseIndent(rawLine, curTextIndent)
					if c.Desc == "" {
						c.Desc = rel
					} else {
						c.Desc += "\n" + rel
					}
				} else if n := len(a.Choices); n > 0 && wrapped(start+i) {
					// The terminal wraps a line only when the next word/rune does
					// not fit; a line that would have fit explains the option.
					c := &a.Choices[n-1]
					rawLine := strings.TrimRight(l, " ")
					c.raw += "\n" + rawLine
					above := strings.TrimRight(opts[i-1], " ")
					switch {
					case c.Desc != "":
						c.Desc += "\n" + trimOptionBaseIndent(rawLine, curTextIndent)
					case !wrappedFromPrevLine(above, l, width):
						c.Desc = trimOptionBaseIndent(rawLine, curTextIndent)
					default:
						c.Label += " " + strings.TrimSpace(l)
					}
				}
				continue
			}
			curTextIndent = numberedOptionTextIndent(l)
			a.Choices = append(a.Choices, Choice{
				Label:   m[3],
				Text:    m[2],
				Current: m[1] != "",
				raw:     m[2] + ". " + strings.TrimRight(m[3], " "),
			})
			continue
		}
		label := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "❯›>▸●➜→"))
		if label == "" {
			continue
		}
		var keys []string
		if cur >= 0 {
			keys = moveKeys(cur, i)
		} else {
			keys = []string{"enter"}
		}
		a.Choices = append(a.Choices, Choice{Label: label, Keys: keys, Current: i == cur, raw: label})
	}
	if numbered {
		curChoice := -1
		for i, c := range a.Choices {
			if c.Current {
				curChoice = i
				break
			}
		}
		if curChoice >= 0 {
			for i := range a.Choices {
				c := &a.Choices[i]
				c.Keys = moveKeys(curChoice, i)
				c.Reject = a.foldedScreen != "" && c.Label == "No" && c.Desc == ""
				if multiSelect {
					agyCheckboxChoice(c)
				}
			}
		}
	}
	if len(a.Choices) < 2 || len(a.Choices) > 9 {
		a.Choices = nil
	}
	question, complete := approvalQuestion(lines, rules, start, scoped, explicitBoundary)
	a.Question = question
	_, quota := agyQuotaExhaustedDialog(a) // its options say all of it
	a.Truncated = a.foldedScreen != "" || (!complete || strings.TrimSpace(question) == "") && !quota
	return a
}

// cells: how many terminal columns s takes (CJK and full-width take two).
func cells(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x1100 && (r <= 0x115f || (r >= 0x2e80 && r <= 0xa4cf) || (r >= 0xac00 && r <= 0xd7a3) ||
			(r >= 0xf900 && r <= 0xfaff) || (r >= 0xfe30 && r <= 0xfe4f) || (r >= 0xff00 && r <= 0xff60) || (r >= 0xffe0 && r <= 0xffe6)) {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func trimBlank(ls []string) []string {
	for len(ls) > 0 && strings.TrimSpace(ls[0]) == "" {
		ls = ls[1:]
	}
	for len(ls) > 0 && strings.TrimSpace(ls[len(ls)-1]) == "" {
		ls = ls[:len(ls)-1]
	}
	return ls
}

func tailSlice(ls []string, n int) []string {
	if len(ls) > n {
		return ls[len(ls)-n:]
	}
	return ls
}

func tailLines(s string, n int) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimRight(l, " \t")
		if strings.TrimSpace(strings.Trim(l, "─━═│╭╮╰╯")) == "" {
			continue
		}
		keep = append(keep, l)
	}
	return strings.Join(tailSlice(keep, n), "\n")
}

// activityLine is what a working agent says it is doing ("Thinking…",
// "Running tests…"): the bottom of its screen without the input box, the
// key hints and the spinner, which mean nothing outside the terminal. The
// status line's own counters ("42s · ↓ 1.8k tokens") come back as meta.
var (
	liveHint    = regexp.MustCompile(`\s*[(（][^()（）]*(esc to (interrupt|cancel)|ctrl\+c)[^()（）]*[)）]`)
	liveParen   = regexp.MustCompile(`\s*[(（]([^()（）]*)[)）]\s*$`)
	liveKey     = regexp.MustCompile(`(?i)\besc\b|ctrl\+|to (interrupt|cancel|expand)`)
	liveDigit   = regexp.MustCompile(`\d`)
	liveChrome  = regexp.MustCompile(`(?i)esc to (interrupt|cancel)|shift\+tab|for shortcuts|auto mode|bypass permissions|accept edits|plan mode|ctrl\+[a-z] to |^[❯>›]( |$)|^[⏵▸►»⏎]|⏎ send`)
	liveBullet  = regexp.MustCompile(`^[✻✽✢✶✳✺✹✸✷·*•◐◓◑◒◔◕○●⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷]+\s*`)
	liveSpinner = regexp.MustCompile(`^[✻✽✢✶✳✺✹✸✷·*◐◓◑◒◔◕⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷]`) // animated: a status line
)

func activityLineForKind(kind, screen string) (text, meta string) {
	if externalKinds[kind] == "codex" {
		screen = stripCodexQueueBlock(screen)
	}
	return activityLine(screen)
}

func activityLine(screen string) (text, meta string) {
	var keep []string
	status, statusMeta := "", ""
	for _, l := range strings.Split(screen, "\n") {
		l = strings.TrimSpace(strings.Trim(strings.TrimSpace(l), "│┃|"))
		hinted := liveHint.MatchString(l)
		m := ""
		if liveSpinner.MatchString(l) || hinted {
			l, m = splitCounters(l)
		}
		l = strings.TrimSpace(liveHint.ReplaceAllString(l, ""))
		if l == "" || strings.Trim(l, "─━═╭╮╰╯ ") == "" || liveChrome.MatchString(l) {
			continue
		}
		spun := liveSpinner.MatchString(l)
		l = strings.TrimSpace(liveBullet.ReplaceAllString(l, ""))
		if hinted || spun {
			status, statusMeta = l, m // the agent's own status line wins
		}
		keep = append(keep, l)
	}
	if status != "" {
		return status, statusMeta
	}
	return strings.Join(tailSlice(keep, 2), "\n"), ""
}

// splitCounters takes a status line's closing parenthetical apart:
// "Thinking… (42s · ↓ 1.8k tokens · esc to interrupt)" is "Thinking…" with
// "42s · ↓ 1.8k tokens"; the key hints go.
func splitCounters(l string) (string, string) {
	m := liveParen.FindStringSubmatchIndex(l)
	if m == nil {
		return l, ""
	}
	var counters []string
	for _, p := range strings.FieldsFunc(l[m[2]:m[3]], func(r rune) bool { return r == '·' || r == '•' }) {
		p = strings.TrimSpace(p)
		switch {
		case p == "" || liveKey.MatchString(p):
		case liveDigit.MatchString(p):
			counters = append(counters, p)
		default:
			return l, "" // words, not counters: leave the line as it is
		}
	}
	return strings.TrimSpace(l[:m[0]]), strings.Join(counters, " · ")
}

// ---------------------------------------------------------------- streaming

const paneChatRoute = "GET /api/panes/{id}/chat"

// streamChat wraps an agent terminal as a conversation: structured messages
// from the agent's own transcript, plus a live card with what the terminal is
// showing right now (progress, or the question it is blocked on).
func (s *Server) streamChat(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sse, ok := newSSE(w)
	if !ok {
		return
	}
	cache := map[string]*transcript{}
	var delegated delegatedSignal
	watchDelegated := r.URL.Query().Get("delegated") == "1"
	var (
		tr                       *transcript
		lastLive                 []byte
		lastLog, lastMeta        string
		startupText, lastStartup string
		lastAsk                  *Approval
		lastAskSig               string
		askMisses                int
		queuedAgy                []string
		queuedCodex              []string
		codexQueue               codexQueueTracker
		beat                     = time.Now()
		ms                       msgSync
		woke                     time.Time
		routerPane               bool
		target                   paneTarget
		targetAt                 time.Time
	)
	wake, unsubscribe := s.wakes.subscribe(id)
	defer unsubscribe()
	send := func(ev string, v any) bool {
		b, _ := json.Marshal(v)
		beat = time.Now()
		return sse.send(ev, b) == nil
	}
	// next keeps the connection alive and waits for the next round.
	next := func() bool {
		if time.Since(beat) > 15*time.Second {
			if err := sse.comment(); err != nil {
				return false
			}
			beat = time.Now()
		}
		return pollAfter(r.Context().Done(), wake, pollRates{normal: 700 * time.Millisecond, quick: 100 * time.Millisecond}, &woke)
	}
	for {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		observation := s.observeRouterLogin(id)
		var info struct {
			Agent agentDetail `json:"agent"`
		}
		err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": id}, &info)
		kind, status := "", "shell"
		cwd := deref(info.Agent.Cwd)
		if err == nil && info.Agent.Agent != nil {
			kind, status = *info.Agent.Agent, info.Agent.Status
			// herdr says "idle" while a startup dialog is up (Codex's hooks
			// review, a folder trust); the header already shows it as needing
			// you, and the card with its choices belongs here too.
			if kind == "" && status == "idle" && s.herdr.idleButAsking(ctx, id) {
				status = "blocked"
			}
		} else if err != nil {
			// No agent here (a shell, one still starting), or no answer at
			// all: the latter is tried again, not shown as a shell.
			e := err
			if notFound(err) {
				var pane Pane
				pane, e = s.herdr.Pane(ctx, id)
				cwd = deref(pane.Cwd)
			}
			if notFound(e) {
				cancel()
				send("gone", map[string]any{"error": e.Error()})
				return
			}
			if e != nil {
				cancel()
				if !next() {
					return
				}
				continue
			}
		}

		routerPane = routerPane || s.isWorkbenchRouterDir(cwd)
		private := s.privateWorkbenchPane(id)
		needBoundary := routerPane || cwd == "" && (s.node || s.currentSuper() != nil)
		var nextTr *transcript
		if err == nil && kind != "" {
			nextTr = s.transcriptFor(id, id, info.Agent, cache)
		}
		// A new transcript is how a session switch shows up here.
		switched := nextTr != tr || kind != target.Kind
		if switched || time.Since(targetAt) >= chatTargetEvery {
			next, err := s.chatTarget(ctx, id, kind, info.Agent)
			if err == nil {
				target, targetAt = next, time.Now()
			} else if pc := (*paneChangedError)(nil); errors.As(err, &pc) && pc.Reason == paneChangedGone {
				cancel()
				send("gone", map[string]any{"error": err.Error()})
				return
			} else if switched {
				target, targetAt = paneTarget{}, time.Time{}
			}
		}
		if nextTr != tr {
			tr, lastLog, queuedAgy, queuedCodex = nextTr, "", nil, nil
			codexQueue.reset()
			startupText, lastStartup = "", ""
			if !send("reset", map[string]any{}) {
				cancel()
				return
			}
		}
		// Until a process read succeeds there is no target to name: the page
		// keeps the one /api/state gave it rather than a bare shell's.
		known := !targetAt.IsZero() && target.Kind == kind
		meta := kind + "|" + status + "|" + boolStr(tr != nil) + "|" + boolStr(known) + "|" + target.Kind + "|" + target.Session + "|" + target.Gen
		if meta != lastMeta {
			lastMeta = meta
			m := map[string]any{"kind": kind, "status": status, "structured": tr != nil}
			if known {
				m["target"] = target
			}
			if !send("meta", m) {
				cancel()
				return
			}
		}
		if tr != nil {
			if lastLog == "" {
				if err := tr.load(r.Context(), sse.replayProgress, true); err != nil && compressedCodex(tr.path, tr.format) {
					cancel()
					send("load-error", map[string]string{"error": "读取 Codex 会话失败"})
					return
				}
				ms = msgSync{tailDelta: r.URL.Query().Get("patch") == "append"}
			}
			if lastLog == "" || tr.update() {
				lastLog = "-"
				if p := ms.patch(tr); p != nil && !send("patch", p) {
					cancel()
					return
				}
			}
		}
		if !private && (tr == nil || len(tr.view()) == 0) {
			// Before the first transcript message, explain a missing conversation
			// with a diagnostic event that contains only the issue category.
			if res, e := s.herdr.Read(ctx, id, "recent_unwrapped", "text", 400); e == nil {
				if tr == nil && res.Text != lastLog {
					lastLog = res.Text
					if !s.privateWorkbenchScrollback(ctx, id) && !send("log", map[string]any{"text": res.Text}) {
						cancel()
						return
					}
				}
				if res.Text != startupText {
					startupText = res.Text
					if kind := startupIssue(res.Text); kind != lastStartup {
						lastStartup = kind
						if !send("startup", map[string]string{"kind": kind}) {
							cancel()
							return
						}
					}
				}
			}
		}

		// Live card: progress while working, the question while blocked.
		live := map[string]any{"status": status}
		// Wait for evidence of a public Router turn before showing terminal details.
		publicLive := !private && (tr == nil || !tr.wbTurn) && (!needBoundary || tr != nil && tr.wbBoundary)
		if watchDelegated && publicLive && !routerPane && cwd != "" && supportedDelegated(externalKinds[kind]) && known {
			scope := delegatedPaneScope(id, externalKinds[kind], target.Session, cwd, info.Agent.Session)
			live["delegated_sig"] = delegated.update(s, scope)
		}
		if !publicLive {
			lastAsk, lastAskSig, askMisses, queuedAgy, queuedCodex = nil, "", 0, nil, nil
			codexQueue.reset()
		} else if status == "blocked" {
			// A read that fails (a slow link to the node) keeps the card on
			// screen: dropping it would take it away and bring it back.
			observation = observation.forAgent(info.Agent)
			if text, e := s.readApprovalScreen(ctx, id, observation); e == nil {
				if externalKinds[kind] == "agy" {
					queuedAgy = agyQueuePreview(text)
				} else if externalKinds[kind] == "codex" {
					queuedCodex = codexChatQueuedRaw(text)
				}
				a, asking := visibleApprovalForKind(text, kind)
				if asking {
					sig := askSig(a)
					a = s.presentApproval(a, id, observation)
					lastAsk, lastAskSig, askMisses = &a, sig, 0
				} else if _, left := screenLeftDialog(kind, text); left {
					askMisses++
					if lastAsk == nil || askMisses >= blockedClearSamples {
						lastAsk, lastAskSig = nil, ""
					}
				} else if lastAsk != nil && lastAskSig != "" && askMisses == 0 {
					askMisses = 1
				} else {
					lastAsk, lastAskSig, askMisses = &a, "", 0
				}
			}
			if lastAsk != nil {
				live["approval"] = lastAsk
				live["approval_sig"] = lastAskSig
			}
		} else {
			lastAsk, lastAskSig, askMisses = nil, "", 0
			if status == "working" || externalKinds[kind] == "agy" && len(queuedAgy) != 0 ||
				externalKinds[kind] == "codex" && (len(queuedCodex) != 0 || lastLive == nil) {
				if res, e := s.herdr.Read(ctx, id, "detection", "text", 0); e == nil {
					if status == "working" {
						live["tail"], live["meta"] = activityLineForKind(kind, res.Text)
					}
					if externalKinds[kind] == "agy" {
						queuedAgy = agyQueuePreview(res.Text)
					} else if externalKinds[kind] == "codex" {
						queuedCodex = codexChatQueuedRaw(res.Text)
					}
				}
			}
		}
		if publicLive {
			var queued []string
			switch externalKinds[kind] {
			case "agy":
				queued = queuedAgy
			case "claude":
				if tr != nil && (status == "working" || status == "blocked") {
					queued = tr.claudeQueuePreview()
				}
			case "codex":
				queued = codexQueue.preview(queuedCodex, tr)
			}
			if len(queued) != 0 {
				live["queued"] = queued
			}
		}
		cancel()
		if !private && s.privateWorkbenchPane(id) {
			live = map[string]any{"status": status}
			lastAsk = nil
		}
		sent, err := sse.sendChangedJSON("live", live, &lastLive)
		if err != nil {
			return
		}
		if sent {
			beat = time.Now()
		}

		if !next() {
			return
		}
	}
}

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func latestAssistant(msgs []*Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if m := msgs[i]; m.Kind == "assistant" && m.Text != "" && !m.Error {
			return m.Text
		}
	}
	return ""
}

const paneLastRoute = "GET /api/panes/{id}/last"

// lastMessage returns the agent's latest reply (or its screen), for the hub's
// worker summaries.
func (s *Server) lastMessage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var info struct {
		Agent agentDetail `json:"agent"`
	}
	trigger := r.URL.Query().Get("trigger")
	wantOutcome := r.URL.Query().Get("outcome") == "1"
	after := r.URL.Query().Get("after") // where the request was delivered, not checked against the reply
	reqSession := strings.TrimSpace(r.URL.Query().Get("session"))
	if r.URL.Query().Get("proof") == "1" {
		writeJSON(w, http.StatusOK, map[string]any{"proof": s.localTurnProof(r.Context(), id, r.URL.Query().Get("kind"), reqSession, trigger)})
		return
	}
	screen := trigger == "" && r.URL.Query().Get("screen") != "0" && !s.privateWorkbenchPane(id)
	var cwd string
	knownPublic := false
	// An agent that has exited is known only to the hub. Its log is read just
	// for the answer to one numbered request.
	kind := r.URL.Query().Get("exited")
	exited := kind != "" && trigger != "" && reqSession != ""
	var since int64
	if exited {
		if v := r.URL.Query().Get("since"); v != "" {
			var err error
			if since, err = strconv.ParseInt(v, 10, 64); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad since"})
				return
			}
		}
		dir := r.URL.Query().Get("cwd")
		info.Agent = agentDetail{Agent: &kind, Cwd: &dir, Session: &agentSession{Kind: "id", Value: reqSession}}
	}
	if exited || s.herdr.Call(r.Context(), "agent.get", map[string]any{"target": id}, &info) == nil {
		cwd = deref(info.Agent.Cwd)
		actualSession := ""
		if info.Agent.Session != nil {
			actualSession = strings.TrimSpace(info.Agent.Session.Value)
		}
		if wantOutcome && reqSession != "" {
			if actualSession != "" && actualSession != reqSession {
				writeJSON(w, http.StatusConflict, map[string]any{
					"error":   "session_mismatch",
					"pane":    id,
					"session": actualSession,
				})
				return
			}
			if info.Agent.Session == nil {
				info.Agent.Session = &agentSession{Kind: "id", Value: reqSession}
				actualSession = reqSession
			}
		} else if info.Agent.Session == nil && reqSession != "" {
			info.Agent.Session = &agentSession{Kind: "id", Value: reqSession}
			actualSession = reqSession
		}
		if tr := s.transcriptFor("last:"+id, id, info.Agent, map[string]*transcript{}); tr != nil {
			turn := tr.turnState()
			loadErr := tr.load(r.Context(), nil, false)
			if loadErr != nil {
				log.Printf("duomu: read latest message: %v", loadErr)
				if !screen {
					writeJSON(w, http.StatusBadGateway, map[string]any{
						"error": "transcript_read_failed",
					})
					return
				}
			}
			answer := trigger != "" || r.URL.Query().Get("screen") == "0"
			var reply turnAnswer
			switch {
			case exited:
				reply = tr.exitedAnswer(trigger, since, turn)
			case answer:
				reply = tr.answerFor(trigger, after, turn)
			}
			if answer {
				turn = reply.turn
			}
			text, noReply := reply.text, reply.noReply
			if turn != turnUnmarked && loadErr == nil {
				w.Header().Set(nodeTurnHeader, string(turn))
			}
			toolErr := false
			if trigger == "" {
				page, _ := tr.publicPage()
				if !answer {
					text = latestAssistant(page.Messages)
				}
				if loadErr == nil {
					toolErr = transcriptLastTurnToolError(page.Messages)
				}
			}
			if text != "" {
				out := map[string]any{"text": text}
				if trigger != "" {
					out["trigger"] = trigger
				}
				if exited {
					out["exited"] = true
				}
				if reply.past {
					out["past"] = true
				}
				if toolErr {
					out["last_turn_tool_error"] = true
				}
				if wantOutcome {
					out["pane"] = id
					if actualSession != "" {
						out["session"] = actualSession
					}
				}
				writeJSON(w, 200, out)
				return
			}
			if wantOutcome && loadErr == nil {
				out := map[string]any{
					"has_transcript":       true,
					"last_turn_tool_error": toolErr,
					"pane":                 id,
				}
				if actualSession != "" {
					out["session"] = actualSession
				}
				writeJSON(w, 200, out)
				return
			}
			if noReply && loadErr == nil {
				writeJSON(w, 200, map[string]any{"trigger": trigger, "no_reply": true})
				return
			}
			if tr.wbTurn {
				writeJSON(w, 404, map[string]any{"error": "no transcript"})
				return
			}
			knownPublic = tr.wbBoundary
		}
	}
	if !screen {
		writeJSON(w, 404, map[string]any{"error": "no transcript"})
		return
	}
	if cwd == "" {
		pane, err := s.herdr.Pane(r.Context(), id)
		if err != nil {
			writeJSON(w, 404, map[string]any{"error": "pane not found"})
			return
		}
		cwd = deref(pane.Cwd)
	}
	if !knownPublic && (s.isWorkbenchRouterDir(cwd) || cwd == "" && (s.node || s.currentSuper() != nil)) {
		writeJSON(w, 404, map[string]any{"error": "no transcript"})
		return
	}
	if res, err := s.herdr.Read(r.Context(), id, "detection", "text", 0); err == nil && !s.privateWorkbenchScrollback(r.Context(), id) {
		if s.node {
			setDualHeader(w.Header(), nodeTerminalFallbackHeader, "1")
		}
		writeJSON(w, 200, map[string]any{"text": tailLines(res.Text, 14)})
		return
	}
	writeJSON(w, 404, map[string]any{"error": "pane not found"})
}

const paneAskRoute = "GET /api/panes/{id}/ask"

// paneAsk: the dialog a pane is showing, if any, so it can be answered from
// Duomu's conversation without opening the pane.
func (s *Server) paneAsk(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.privateWorkbenchPane(id) {
		writeJSON(w, 200, map[string]any{"asking": false})
		return
	}
	observation := s.observeRouterLogin(id)
	var kind string
	if observation.pane != "" {
		var found struct {
			Agent agentDetail `json:"agent"`
		}
		err := s.herdr.Call(r.Context(), "agent.get", map[string]any{"target": id}, &found)
		if err == nil {
			kind = deref(found.Agent.Agent)
			observation = observation.forAgent(found.Agent)
		} else {
			observation = routerLoginObservation{}
		}
	}
	if kind == "" {
		pane, err := s.herdr.Pane(r.Context(), id)
		if err != nil {
			fail(w, err)
			return
		}
		kind = deref(pane.Agent)
	}
	text, err := s.readApprovalScreen(r.Context(), id, observation)
	if s.privateWorkbenchPane(id) {
		writeJSON(w, 200, map[string]any{"asking": false})
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	a, asking := visibleApprovalForKind(text, kind)
	if !asking {
		writeJSON(w, 200, map[string]any{"asking": false})
		return
	}
	sig := askSig(a)
	a = s.presentApproval(a, id, observation)
	writeJSON(w, 200, map[string]any{"asking": true, "approval": a, "sig": sig})
}

// askOf turns a question to the human into an ask item: Claude's
// AskUserQuestion, or the Claude app's end-of-turn box (its wrap_up tool,
// whose buttons just send their label back as the human's reply).
func askOf(name string, raw json.RawMessage) *Message {
	switch {
	case name == "AskUserQuestion":
		var in struct {
			Questions []struct {
				Question string `json:"question"`
				Header   string `json:"header"`
				Options  []struct {
					Label string `json:"label"`
				} `json:"options"`
			} `json:"questions"`
		}
		if json.Unmarshal(raw, &in) != nil || len(in.Questions) == 0 {
			return nil
		}
		m := &Message{Kind: "ask", Name: name}
		var qs []string
		for _, q := range in.Questions {
			qs = append(qs, q.Question)
		}
		m.Text = strings.Join(qs, "\n")
		if len(in.Questions) == 1 {
			for _, o := range in.Questions[0].Options {
				m.Options = append(m.Options, o.Label)
			}
		}
		return m
	case strings.HasSuffix(name, "__wrap_up"):
		var in struct {
			Recap   string `json:"recap"`
			Ask     string `json:"ask"`
			Actions []struct {
				Label  string `json:"label"`
				Action string `json:"action"`
			} `json:"actions"`
		}
		if json.Unmarshal(raw, &in) != nil || (in.Ask == "" && in.Recap == "") {
			return nil
		}
		if in.Ask == "" {
			return &Message{Kind: "ask", Name: "recap", Input: in.Recap} // where the turn left things
		}
		m := &Message{Kind: "ask", Name: "wrap_up", Text: in.Ask, Input: in.Recap}
		for _, a := range in.Actions {
			if a.Action == "" && a.Label != "" {
				m.Options = append(m.Options, a.Label)
			}
		}
		return m
	}
	return nil
}

// promptText reads a queued prompt: a string, or blocks of text and images.
func promptText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return unwrapPastedContent(s)
	}
	var blocks []struct {
		Type   string      `json:"type"`
		Text   string      `json:"text"`
		Source imageSource `json:"source"`
	}
	json.Unmarshal(raw, &blocks)
	var out []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if text := unwrapPastedContent(b.Text); !noise(text) {
				out = append(out, text)
			}
		case "image":
			out = append(out, imageToken(b.Source))
		}
	}
	return strings.Join(out, "\n")
}
