package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// An agent logs what it was sent the moment it takes it: Claude writes the
// user line, or a queue-operation line while busy; Codex its rollout.
// Antigravity writes USER_INPUT when it starts processing the message.

const (
	promptLogMax  = 8 << 20 // the most of a log one look reads
	promptLogTail = 4 << 20 // how far back a look after a restart reads
)

// promptLogged finds probe in the log of the agent in pane, in what was
// written past offset since (negative: that many bytes from the end). size
// is where the log ends now; ok is false when there is no log to read.
func (s *Server) promptLogged(ctx context.Context, pane, probe string, since int64) (size int64, found, ok bool) {
	if local, machine := split(pane); machine != "" {
		return s.nodeLogged(ctx, machine, local, probe, since)
	}
	path := s.promptLogPath(ctx, pane)
	if path == "" {
		return 0, false, false
	}
	return logHas(path, probe, since)
}

func (s *Server) promptLogPath(ctx context.Context, pane string) string {
	var info struct {
		Agent agentDetail `json:"agent"`
	}
	// Session metadata is enough. The fleet call also reads the terminal to fix dialog status.
	raw, err := s.herdr.local.conn.call(ctx, "agent.get", map[string]any{"target": pane})
	if err != nil || json.Unmarshal(raw, &info) != nil {
		return ""
	}
	return s.promptLogPathFor(ctx, pane, info.Agent)
}

func (s *Server) promptLogPathFor(ctx context.Context, pane string, agent agentDetail) string {
	if externalKinds[deref(agent.Agent)] == "agy" {
		var kind, value string
		if session := agent.Session; session != nil {
			kind, value = session.Kind, session.Value
		}
		path, _ := s.agyPaneSession(ctx, pane, deref(agent.Cwd), kind, value)
		return transcriptPath(path, "agy")
	}
	tr := s.transcriptFor("logged:"+pane, pane, agent, map[string]*transcript{})
	if tr == nil {
		return ""
	}
	return tr.path
}

// nodeLogged asks the node of machine, where that agent's log lives.
func (s *Server) nodeLogged(ctx context.Context, machine, pane, probe string, since int64) (int64, bool, bool) {
	c, err := s.herdr.Client(machine)
	if err != nil {
		return 0, false, false
	}
	var out struct {
		Size       int64 `json:"size"`
		Found      bool  `json:"found"`
		EventProbe bool  `json:"event_probe"`
	}
	p := "/api/panes/" + url.PathEscape(pane) + "/logged?since=" + strconv.FormatInt(since, 10) + "&probe=" + url.QueryEscape(probe)
	if nodeJSON(ctx, c, "GET", p, nil, &out) != nil {
		return 0, false, false
	}
	// An older node only reports a raw substring match.
	if eventLogProbe(probe) && !out.EventProbe {
		return 0, false, false
	}
	return out.Size, out.Found, true
}

// sessionLogSize is how long a conversation's log is now, found by its own ID
// rather than by what herdr reports for the pane.
func (s *Server) sessionLogSize(ctx context.Context, pane, kind, session, cwd string) (int64, bool) {
	if local, machine := split(pane); machine != "" {
		c, err := s.herdr.Client(machine)
		if err != nil {
			return 0, false
		}
		q := url.Values{"log_session": {session}, "kind": {kind}, "cwd": {cwd}}
		var out struct {
			Size int64 `json:"size"`
		}
		err = nodeJSON(ctx, c, "GET", "/api/panes/"+url.PathEscape(local)+"/logged?"+q.Encode(), nil, &out)
		return out.Size, err == nil
	}
	agent := agentDetail{Agent: &kind, Cwd: &cwd, Session: &agentSession{Kind: "id", Value: session}}
	tr := s.transcriptForContext(ctx, "size:"+pane, pane, agent, map[string]*transcript{})
	if session == "" || tr == nil {
		return 0, false
	}
	size, _, ok := logHas(tr.path, "", 0)
	return size, ok
}

// paneLogged serves promptLogged and sessionLogSize for this machine's panes.
func (s *Server) paneLogged(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if session := q.Get("refusal_session"); session != "" {
		writeJSON(w, 200, s.claudeTurnEvidence(session, q["event"]))
		return
	}
	if session := q.Get("log_session"); session != "" {
		size, ok := s.sessionLogSize(r.Context(), r.PathValue("id"), q.Get("kind"), session, q.Get("cwd"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no log"})
			return
		}
		writeJSON(w, 200, map[string]any{"size": size})
		return
	}
	since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
	if ids := q["event"]; len(ids) != 0 {
		if q.Get("baseline") == "1" {
			cursor, ok := s.promptEventBaseline(r.Context(), r.PathValue("id"), ids[0])
			writeJSON(w, 200, map[string]any{"cursor": cursor, "baseline_ok": ok})
			return
		}
		mark := promptEventCursor{Generation: q.Get("generation"), Offset: since, Anchor: q.Get("anchor"), Nonce: q.Get("nonce")}
		result := s.promptEventsWithMode(r.Context(), r.PathValue("id"), ids, mark, q.Get("strict") == "1")
		writeJSON(w, 200, result)
		return
	}
	size, found, ok := s.promptLogged(r.Context(), r.PathValue("id"), q.Get("probe"), since)
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "no log"})
		return
	}
	writeJSON(w, 200, map[string]any{"size": size, "found": found, "event_probe": eventLogProbe(q.Get("probe"))})
}

// logHas reads path from since (see promptLogged) and looks for probe as a
// JSON log writes it.
func logHas(path, probe string, since int64) (size int64, found, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, false, false
	}
	size = fi.Size()
	if probe == "" {
		return size, false, true
	}
	b, since, err := readPromptLog(f, size, since)
	if err != nil {
		return size, false, false
	}
	if !eventLogProbe(probe) {
		return size, bytes.Contains(b, []byte(jsonInner(probe))), true
	}
	encoded := []byte(jsonInner(probe))
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		if bytes.Contains(line, encoded) && strings.Contains(eventLogText(line), probe) {
			return size, true, true
		}
	}
	return since + int64(bytes.LastIndexByte(b, '\n')+1), false, true
}

func readPromptLog(f *os.File, size, since int64) ([]byte, int64, error) {
	switch {
	case since < 0:
		since = max(0, size+since)
	case since > size: // rewritten since: read it all
		since = 0
	}
	if _, err := f.Seek(since, io.SeekStart); err != nil {
		return nil, since, err
	}
	b, err := io.ReadAll(io.LimitReader(f, promptLogMax))
	return b, since, err
}

func eventLogProbe(probe string) bool {
	return strings.HasPrefix(probe, "\n#t") && strings.HasSuffix(probe, " · ")
}

// Only agent input records establish delivery; replies and tool output can
// also mention the same event ID.
func eventLogText(line []byte) string {
	var row struct {
		Type      string          `json:"type"`
		Operation string          `json:"operation"`
		Sidechain bool            `json:"isSidechain"`
		Meta      bool            `json:"isMeta"`
		Compact   bool            `json:"isCompactSummary"`
		Content   json.RawMessage `json:"content"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type   string          `json:"type"`
			Prompt json.RawMessage `json:"prompt"`
		} `json:"attachment"`
		Payload struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(line, &row); err != nil || row.Sidechain || row.Meta || row.Compact {
		return ""
	}
	var content json.RawMessage
	switch {
	case row.Type == "USER_INPUT":
		text := textOf(row.Content)
		if request := agyRequestRe.FindStringSubmatch(text); request != nil {
			return request[1]
		}
		return text
	case row.Type == "queue-operation" && row.Operation == "enqueue":
		content = row.Content
	case row.Type == "user":
		text := textOf(row.Message.Content)
		if isClaudeCompactContinuation(text) {
			return ""
		}
		return text
	case row.Type == "attachment" && row.Attachment.Type == "queued_command":
		content = row.Attachment.Prompt
	case row.Type == "response_item" && row.Payload.Type == "message" && row.Payload.Role == "user":
		content = row.Payload.Content
	}
	return textOf(content)
}
