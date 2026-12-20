package duomu

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var delegatedAgentRef = regexp.MustCompile(`(?i)agentId:\s*([a-zA-Z0-9_-]+)`)

func (s *Server) delegatedClaude(d delegatedScope, now time.Time) []delegatedTask {
	for _, dir := range s.claudeConfigDirs(d.config) {
		dir = realDir(dir)
		if dir == "" {
			continue
		}
		path := d.path
		if path == "" {
			path = claudeSessionLog(dir, d.session)
		}
		rel := delegatedRelative(dir, path)
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) != 3 || parts[0] != "projects" || parts[2] != d.session+".jsonl" {
			continue
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			continue
		}
		if f, _, err := openDelegatedFile(root, rel); err != nil {
			root.Close()
			continue
		} else {
			f.Close()
		}
		tasks := s.scanClaudeDelegated(root, rel, now)
		root.Close()
		return tasks
	}
	return nil
}

type claudeDelegatedState struct {
	title, status string
	at            time.Time
}

func (s *Server) scanClaudeDelegated(root *os.Root, parent string, now time.Time) []delegatedTask {
	session := strings.TrimSuffix(parent, ".jsonl")
	dir := filepath.Join(session, "subagents")
	entries := delegatedEntries(root, dir)
	workflowDir := filepath.Join(dir, "workflows")
	workflows := delegatedEntries(root, workflowDir)
	if len(entries) == 0 && len(workflows) == 0 {
		return nil
	}
	states := s.delegated.claude.read(root, parent, func(b []byte, _ time.Time) map[string]claudeDelegatedState {
		return claudeDelegatedResults(b)
	})
	seen := map[string]bool{}
	var tasks []delegatedTask
	for _, e := range entries {
		name := strings.TrimPrefix(e.Name(), "agent-")
		if name == e.Name() || !e.Type().IsRegular() {
			continue
		}
		id := strings.TrimSuffix(strings.TrimSuffix(name, ".meta.json"), ".jsonl")
		if id == name || seen[id] || !delegatedComponent.MatchString(id) {
			continue
		}
		seen[id] = true
		var meta struct{ AgentType, Description, Name string }
		if err := readLeaderJSON(root, filepath.Join(dir, "agent-"+id+".meta.json"), 16<<10, &meta); err != nil {
			meta = struct{ AgentType, Description, Name string }{}
		}
		st := states[id]
		t := delegatedTask{ID: "claude-" + id, Source: "claude_agent", Title: cmp.Or(delegatedShort(meta.Description, 160), delegatedShort(meta.Name, 160), st.title, meta.AgentType, id), Status: st.status, LogReason: "log_pending"}
		t.attachLog(root, filepath.Join(dir, "agent-"+id+".jsonl"), "claude")
		if t.Status == "" {
			t.Status = "done"
			data, _ := delegatedRead(root, t.path, delegatedMaxTail, true)
			marker := claudeDelegatedTail(data, &t)
			if marker != "" {
				t.Status = marker
			} else if t.Updated.IsZero() || now.Sub(t.Updated) < time.Minute {
				t.Status = "running"
			}
		}
		t.start(st.at, now)
		tasks = append(tasks, t)
	}
	for _, entry := range workflows {
		id := entry.Name()
		if !entry.IsDir() || !delegatedComponent.MatchString(id) {
			continue
		}
		t := delegatedTask{ID: "workflow-" + id, Source: "claude_workflow", Title: id, Status: "running", LogReason: "log_pending"}
		t.attachLog(root, filepath.Join(workflowDir, id, "journal.jsonl"), "workflow")
		if summary, ok := leaderWorkflowSummary(root, session, id); ok {
			t.Status = "done"
			if summary.State != "completed" || summary.Failed > 0 {
				t.Status = "failed"
			}
		}
		tasks = append(tasks, t)
	}
	return tasks
}

func claudeDelegatedResults(b []byte) map[string]claudeDelegatedState {
	out := map[string]claudeDelegatedState{}
	calls := map[string]claudeDelegatedState{}
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		var row struct {
			Type, Timestamp string
			Message         struct {
				Content []struct {
					delegatedBlock
					ToolID string `json:"tool_use_id"`
				}
			}
			ToolUseResult struct{ AgentID, Status string } `json:"toolUseResult"`
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		for _, block := range row.Message.Content {
			if block.Type == "tool_use" && (block.Name == "Agent" || block.Name == "Task") {
				at, _ := time.Parse(time.RFC3339Nano, row.Timestamp)
				calls[block.ID] = claudeDelegatedState{title: delegatedShort(block.Input.Description, 160), at: at}
			}
			if block.Type != "tool_result" {
				continue
			}
			call, ok := calls[block.ToolID]
			if !ok {
				continue
			}
			id := row.ToolUseResult.AgentID
			if id == "" {
				if match := delegatedAgentRef.FindStringSubmatch(delegatedContent(block.Content)); len(match) > 0 {
					id = match[1]
				}
			}
			if !delegatedComponent.MatchString(id) {
				continue
			}
			switch strings.ToLower(row.ToolUseResult.Status) {
			case "async_launched", "running":
				call.status = ""
			case "blocked", "awaiting_permission":
				call.status = "blocked"
			case "failed", "error":
				call.status = "failed"
			default:
				call.status = "done"
			}
			if block.IsError {
				call.status = "failed"
			}
			out[id] = call
		}
	}
	return out
}

func claudeDelegatedTail(b []byte, t *delegatedTask) string {
	status := ""
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		var row struct {
			Type, Subtype, Cwd string
			Message            struct {
				StopReason string `json:"stop_reason"`
			}
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		if row.Cwd != "" {
			t.Cwd = delegatedShort(row.Cwd, 200)
		}
		switch {
		case row.Type == "system" && (row.Subtype == "permission_prompt" || row.Subtype == "permission_request"):
			status = "blocked"
		case row.Type == "system" && (row.Subtype == "agent_error" || row.Subtype == "error"):
			status = "failed"
		case row.Type == "assistant" && row.Message.StopReason == "end_turn":
			status = "done"
		case row.Type == "assistant" || row.Type == "user":
			status = ""
		}
	}
	return status
}
