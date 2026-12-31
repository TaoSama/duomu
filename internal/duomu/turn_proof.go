package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// turnOutcome is how a request's turn ended, by its own log. Anything the log
// does not state outright is turnOutcomeUnknown.
type turnOutcome string

const (
	turnOutcomeUnknown  turnOutcome = ""
	turnOutcomeOpen     turnOutcome = "open"
	turnOutcomeComplete turnOutcome = "complete"
	turnOutcomeFailed   turnOutcome = "failed"
)

const turnProofVersion = 1

// turnProof is what one agent log shows about one request's turn. A node too
// old to send it leaves the zero value, which proves nothing.
type turnProof struct {
	Version int         `json:"version"`
	Session string      `json:"session"`
	Trigger string      `json:"trigger"`
	Outcome turnOutcome `json:"outcome"`
	Tools   bool        `json:"tools"`
	Output  bool        `json:"output"`  // answer text, narration or thinking
	Unknown bool        `json:"unknown"` // a record this version cannot read
}

func (p turnProof) matches(session, trigger string) bool {
	return p.Version == turnProofVersion && trigger != "" && p.Trigger == trigger && session != "" && p.Session == session
}

// failedBeforeWork reports a turn that ended in a stated failure without a
// tool call or a word of output, so running it elsewhere repeats nothing.
func (p turnProof) failedBeforeWork() bool {
	return p.Outcome == turnOutcomeFailed && !p.Tools && !p.Output && !p.Unknown
}

// turnProofRequest names a turn. Without a live pane its log is found by kind
// and session.
type turnProofRequest struct {
	machine, pane, kind, session, trigger string
}

const noPane = "-"

// turnProofWait keeps one stuck computer from using up the tick.
const turnProofWait = 5 * time.Second

// readTurnProof asks the computer that owns the session. A failure proves
// nothing.
func (s *Server) readTurnProof(ctx context.Context, req turnProofRequest) turnProof {
	session, trigger, machine := req.session, req.trigger, req.machine
	if session == "" || trigger == "" || s.herdr == nil {
		return turnProof{}
	}
	local, _ := split(orStr(req.pane, noPane))
	if machine == "" {
		return s.localTurnProof(ctx, local, req.kind, session, trigger)
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		log.Printf("turn proof %s: node %s: %v", trigger, machine, err)
		return turnProof{}
	}
	q := url.Values{"proof": {"1"}, "screen": {"0"}, "kind": {req.kind}, "session": {session}, "trigger": {trigger}}
	var out struct {
		Proof turnProof `json:"proof"`
	}
	if err := nodeJSON(ctx, client, http.MethodGet, "/api/panes/"+url.PathEscape(local)+"/last?"+q.Encode(), nil, &out); err != nil {
		log.Printf("turn proof %s: node %s: %v", trigger, machine, err)
		return turnProof{}
	}
	return out.Proof
}

func (s *Server) localTurnProof(ctx context.Context, pane, kind, session, trigger string) turnProof {
	none := turnProof{Version: turnProofVersion}
	var info struct {
		Agent agentDetail `json:"agent"`
	}
	if pane == noPane {
		info.Agent.Agent = &kind
	} else if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &info); notFound(err) {
		info.Agent.Agent = &kind
	} else if err != nil {
		log.Printf("turn proof %s: agent lookup: %v", trigger, err)
		return none
	}
	if info.Agent.Session == nil {
		info.Agent.Session = &agentSession{Kind: "id", Value: session}
	}
	// herdr may name the session by the path of its log.
	if sessionID(info.Agent.Session.Kind, info.Agent.Session.Value) != session {
		return none
	}
	tr := s.transcriptForContext(ctx, "proof:"+pane, pane, info.Agent, map[string]*transcript{})
	if tr == nil {
		return none
	}
	proof := proveTurn(tr.path, tr.format, trigger)
	proof.Version, proof.Session = turnProofVersion, session
	return proof
}

// proveTurn reads trigger's turn to the end of the log. The turn must be the
// newest one, and every record in it readable.
func proveTurn(path, format, trigger string) turnProof {
	if format != "claude" && format != "codex" {
		return turnProof{}
	}
	f, err := os.Open(path)
	if err != nil {
		log.Printf("turn proof %s: %v", trigger, err)
		return turnProof{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		log.Printf("turn proof %s: %v", trigger, err)
		return turnProof{}
	}
	data, _, err := readPromptLog(f, info.Size(), -promptLogTail)
	if err != nil {
		log.Printf("turn proof %s: %v", trigger, err)
		return turnProof{}
	}
	body, whole := bytes.CutSuffix(data, []byte("\n"))
	if !whole {
		return turnProof{} // the agent is still writing
	}
	tr := newTranscript(path, format)
	probe := []byte(receiptProbe(trigger))
	var proof turnProof
	found := false
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if !found && !bytes.Contains(line, probe) {
			continue
		}
		if !json.Valid(line) {
			if found {
				proof.Unknown = true
			}
			continue
		}
		n := len(tr.msgs)
		tr.line(line)
		for _, m := range tr.msgs[n:] {
			if m.Kind != "user" || m.compact {
				continue
			}
			if tr.replyTrigger != trigger {
				if found {
					return turnProof{} // a newer turn owns the session
				}
				continue
			}
			found = true
			proof = turnProof{Trigger: trigger, Outcome: turnOutcomeOpen}
		}
		if !found {
			continue
		}
		if format == "codex" {
			proof.addCodex(line)
		} else {
			proof.addClaude(line)
		}
	}
	if !found {
		return turnProof{}
	}
	if len(tr.claudeQueue) > 0 {
		proof.Outcome = turnOutcomeOpen // more input is waiting for this session
	}
	return proof
}

func (p *turnProof) usedTool() { p.Outcome, p.Tools = turnOutcomeOpen, true }
func (p *turnProof) wrote()    { p.Outcome, p.Output = turnOutcomeOpen, true }

func (p *turnProof) addClaude(line []byte) {
	var e struct {
		Type      string `json:"type"`
		Sidechain bool   `json:"isSidechain"`
		APIError  bool   `json:"isApiErrorMessage"`
		Message   struct {
			StopReason string          `json:"stop_reason"`
			Content    json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil {
		p.Unknown = true
		return
	}
	if e.Sidechain {
		p.usedTool() // only a tool starts a subagent
		return
	}
	switch {
	case e.Type == "api-request":
		p.Outcome = turnOutcomeOpen
		return
	case e.Type != "assistant":
		return
	case e.APIError:
		p.Outcome = turnOutcomeFailed
		return
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(e.Message.Content, &blocks) != nil {
		p.Unknown = true
		return
	}
	answered := false
	for _, b := range blocks {
		switch b.Type {
		case "text":
			p.wrote()
			answered = answered || strings.TrimSpace(b.Text) != ""
		case "thinking", "redacted_thinking":
			p.wrote()
		default:
			p.usedTool()
		}
	}
	if answered && e.Message.StopReason == "end_turn" {
		p.Outcome = turnOutcomeComplete
	}
}

func (p *turnProof) addCodex(line []byte) {
	var e struct {
		Type    string `json:"type"`
		Payload struct {
			Type  string          `json:"type"`
			Role  string          `json:"role"`
			Error json.RawMessage `json:"error"`
			Last  string          `json:"last_agent_message"`
			Item  struct {
				Type string `json:"type"`
			} `json:"item"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &e) != nil {
		p.Unknown = true
		return
	}
	switch e.Type {
	case "event_msg":
		switch e.Payload.Type {
		case "user_message":
		case "task_started":
			p.Outcome = turnOutcomeOpen
		case "agent_message", "agent_reasoning":
			p.wrote()
		case "error":
			p.Outcome = turnOutcomeFailed
		case "turn_aborted":
			p.Outcome = turnOutcomeUnknown
		case "task_complete":
			failed := len(e.Payload.Error) > 0 && !bytes.Equal(e.Payload.Error, []byte("null"))
			switch {
			case failed:
				p.Outcome = turnOutcomeFailed
			case strings.TrimSpace(e.Payload.Last) != "":
				p.Outcome = turnOutcomeComplete
			case p.Outcome != turnOutcomeFailed: // an error event already ended it
				p.Outcome = turnOutcomeUnknown
			}
		case "item_completed":
			switch e.Payload.Item.Type {
			case "UserMessage":
			case "AgentMessage", "Reasoning":
				p.wrote()
			default:
				p.usedTool()
			}
		default:
			p.addUnlistedCodex(line)
		}
	case "response_item":
		switch e.Payload.Type {
		case "message":
			if e.Payload.Role == "assistant" {
				p.wrote()
			}
		case "reasoning":
			p.wrote()
		default:
			p.addUnlistedCodex(line)
		}
	case "token_usage_record":
		p.wrote() // the model answered, whatever it said or called
	default:
		p.addUnlistedCodex(line)
	}
}

// codexWorkFields are what a tool call, its result or something the model
// said carries, whatever the record is called.
var codexWorkFields = []string{
	"call_id", "arguments", "input", "output", "action", "command", "status", "result", "results", "query", "changes", "path",
	"content", "encrypted_content", "message", "text", "delta", "item", "name", "callId",
}

// addUnlistedCodex judges a record by what it carries, not by its name: Codex
// keeps adding bookkeeping records, and none of them is work. A call that
// carries none of these fields still shows in token_usage_record.
func (p *turnProof) addUnlistedCodex(line []byte) {
	var e struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(line, &e) != nil {
		p.Unknown = true
		return
	}
	for _, field := range codexWorkFields {
		if _, ok := e.Payload[field]; ok {
			p.usedTool()
			return
		}
	}
}
