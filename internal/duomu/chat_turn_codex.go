package duomu

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
)

func codexTurnOutput(name string, raw json.RawMessage) (string, string, bool) {
	output := textOf(raw)
	data := raw
	if output != "" {
		data = []byte(output)
	}
	var wrapped struct {
		Output   *string `json:"output"`
		Metadata struct {
			ExitCode *int   `json:"exit_code"`
			Status   string `json:"status"`
		} `json:"metadata"`
	}
	if json.Unmarshal(data, &wrapped) == nil && wrapped.Output != nil {
		if code := wrapped.Metadata.ExitCode; code != nil && *code != 0 {
			return *wrapped.Output, "退出码 " + strconv.Itoa(*code), false
		}
		if wrapped.Metadata.Status == "in_progress" || wrapped.Metadata.Status == "running" {
			return *wrapped.Output, "", true
		}
		return *wrapped.Output, "", false
	}
	switch name {
	case "exec_command", "write_stdin", "shell", "shell_command", "apply_patch":
		running := strings.Contains(output, "\nProcess running with session ID ")
		return output, turnFailure(output), running
	default:
		return output, "", false
	}
}

type codexToolEvent struct {
	Type     string                   `json:"type"`
	CallID   string                   `json:"call_id"`
	ExitCode *int                     `json:"exit_code"`
	Success  *bool                    `json:"success"`
	Output   string                   `json:"aggregated_output"`
	Stdout   string                   `json:"stdout"`
	Stderr   string                   `json:"stderr"`
	Changes  map[string]codexToolFile `json:"changes"`
}

type codexToolFile struct {
	Type    string `json:"type"`
	Content string `json:"content"`
	Diff    string `json:"unified_diff"`
	Move    string `json:"move_path"`
}

func (t *transcript) codexToolEvent(line []byte) bool {
	var event struct {
		Timestamp string         `json:"timestamp"`
		Payload   codexToolEvent `json:"payload"`
	}
	if json.Unmarshal(line, &event) != nil {
		return false
	}
	p := event.Payload
	m := t.tools[p.CallID]
	if m == nil || m.Kind != "tool" || m.compact || m.wbHidden {
		return false
	}
	output := p.Output
	if output == "" {
		output = strings.TrimSpace(p.Stdout + "\n" + p.Stderr)
	}
	summary := ""
	switch p.Type {
	case "exec_command_end":
		if p.ExitCode == nil {
			return false
		}
		if *p.ExitCode != 0 {
			summary = "退出码 " + strconv.Itoa(*p.ExitCode)
		}
	case "patch_apply_end":
		if p.Success == nil {
			return false
		}
		if !*p.Success {
			summary = "补丁应用失败"
		} else if len(p.Changes) != 0 {
			m.turnFiles = codexToolDiffs(t.turnScope, p.Changes)
			m.ToolFiles = nil
		}
	default:
		return false
	}
	m.toolEvent = true
	m.ToolRunning = false
	m.ToolEndAt = timestampMillis(event.Timestamp)
	m.finishTurnTool(output, false, summary)
	return true
}

func codexToolDiffs(scope turnFileScope, changes map[string]codexToolFile) []*TurnFile {
	var b turnPatchBuilder
	for _, path := range slices.Sorted(maps.Keys(changes)) {
		change := changes[path]
		if change.Move != "" {
			if scope.path(path) == "" {
				continue
			}
			path = change.Move
		}
		f := b.file(scope.path(path))
		if f == nil {
			continue
		}
		switch change.Type {
		case "add":
			b.text(f, "+", change.Content)
		case "delete":
			b.text(f, "-", change.Content)
		case "update":
			inHunk := false
			for line := range strings.SplitSeq(strings.TrimSuffix(change.Diff, "\n"), "\n") {
				line = strings.TrimSuffix(line, "\r")
				inHunk = inHunk || strings.HasPrefix(line, "@@")
				if inHunk {
					b.line(f, line)
				}
			}
			f.Unknown = !inHunk
		default:
			f.Unknown = true
		}
	}
	return b.order
}
