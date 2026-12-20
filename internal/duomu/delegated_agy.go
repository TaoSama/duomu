package duomu

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var delegatedAgyID = regexp.MustCompile(`\btask-[0-9]+\b`)
var delegatedExit = regexp.MustCompile(`(?i)(?:exit(?:ed with)? (?:code|status)[ :=]+)([0-9]+)`)

type agyDelegatedParent struct {
	tasks  map[string]delegatedTask
	timers map[string]bool
}

func delegatedLastExit(b []byte) [][]byte {
	exits := delegatedExit.FindAllSubmatch(b, -1)
	if len(exits) == 0 {
		return nil
	}
	return exits[len(exits)-1]
}

func delegatedDB(path string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(500)"}
	return sql.Open("sqlite", u.String())
}

func (s *Server) delegatedAgy(ctx context.Context, session string, now time.Time) []delegatedTask {
	rows := map[string]delegatedTask{}
	timers := map[string]bool{}
	roots := slices.Compact([]string{s.agyCLIHome(), filepath.Join(s.home, ".gemini", "antigravity")})
	for _, dir := range roots {
		root, err := os.OpenRoot(dir)
		if err != nil {
			continue
		}
		parent := filepath.Join("brain", session, ".system_generated")
		logs := filepath.Join(parent, "tasks")
		entries := delegatedEntries(root, logs)
		if len(entries) > 0 {
			meta := s.delegated.agy.read(root, filepath.Join("brain", session, agyTranscriptRelPath), func(b []byte, _ time.Time) agyDelegatedParent {
				timers := map[string]bool{}
				return agyDelegatedParent{delegatedAgyMetadata(b, timers), timers}
			})
			for id := range meta.timers {
				timers[id] = true
			}
			for _, entry := range entries {
				id, ok := strings.CutSuffix(entry.Name(), ".log")
				if !ok || delegatedAgyID.FindString(id) != id || id == "" || !entry.Type().IsRegular() {
					continue
				}
				t := meta.tasks[id]
				t.ID, t.Source, t.LogReason = id, "agy_command", "log_pending"
				t.Title = cmp.Or(t.Title, t.Command, id)
				t.attachLog(root, filepath.Join(logs, entry.Name()), "text")
				if t.path == "" {
					continue
				}
				if t.Status == "" {
					t.Status = "done"
					if now.Sub(t.Updated) < 15*time.Second {
						t.Status = "running"
					}
				}
				tail, _ := delegatedRead(root, t.path, 4096, true)
				if exit := delegatedLastExit(tail); len(exit) > 0 {
					t.Status = "done"
					if string(exit[1]) != "0" {
						t.Status = "failed"
						t.StatusNote = string(exit[0])
					}
				}
				if t.Started != nil {
					t.start(*t.Started, now)
				}
				if old, ok := rows[id]; !ok || t.Updated.After(old.Updated) || t.Command != "" && old.Command == "" {
					rows[id] = t
				}
			}
		}
		if _, err := delegatedLstat(root, "conversation_summaries.db"); err == nil {
			scanAgyChildren(ctx, root, session, rows, now)
		}
		root.Close()
	}
	tasks := make([]delegatedTask, 0, len(rows))
	for id, t := range rows {
		if !timers[id] {
			if !t.HasLog && t.Source == "agy_child" {
				for _, dir := range roots {
					root, err := os.OpenRoot(dir)
					if err != nil {
						continue
					}
					t.attachLog(root, filepath.Join("brain", strings.TrimPrefix(id, "subagent-"), agyTranscriptRelPath), "agy")
					root.Close()
					if t.HasLog {
						break
					}
				}
			}
			tasks = append(tasks, t)
		}
	}
	return tasks
}

func scanAgyChildren(ctx context.Context, root *os.Root, session string, out map[string]delegatedTask, now time.Time) {
	db, err := delegatedDB(filepath.Join(root.Name(), "conversation_summaries.db"))
	if err != nil {
		return
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT conversation_id, COALESCE(title,''), COALESCE(status,''), last_modified_time, last_user_input_time, COALESCE(killed,0)
		FROM conversation_summaries WHERE parent_conversation_id = ? ORDER BY last_modified_time DESC LIMIT ?`, session, delegatedMaxTasks)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id, title, status string
		var updated, started any
		var killed bool
		if err := rows.Scan(&id, &title, &status, &updated, &started, &killed); err != nil || id == session || !delegatedComponent.MatchString(id) {
			continue
		}
		t := delegatedTask{ID: "subagent-" + id, Source: "agy_child", Status: agyDelegatedState(status), Title: cmp.Or(delegatedShort(title, 160), id), Updated: sqlTime(updated), LogReason: "no_child_transcript"}
		if killed {
			t.Status = "failed"
		}
		t.attachLog(root, filepath.Join("brain", id, agyTranscriptRelPath), "agy")
		t.start(sqlTime(started), now)
		if old, ok := out[t.ID]; !ok || t.Updated.After(old.Updated) || t.Updated.Equal(old.Updated) && t.HasLog && !old.HasLog {
			out[t.ID] = t
		}
	}
}

func agyDelegatedState(status string) string {
	switch strings.TrimPrefix(strings.ToUpper(status), "CASCADE_RUN_STATUS_") {
	case "RUNNING":
		return "running"
	case "BLOCKED", "WAITING_FOR_APPROVAL", "WAITING_FOR_USER":
		return "blocked"
	case "ERROR", "ERROR_MESSAGE", "FAILED", "CANCELLED", "CANCELED":
		return "failed"
	default:
		return "done"
	}
}

type delegatedAgyCall struct {
	Name string
	Args map[string]json.RawMessage
}

func (c delegatedAgyCall) arg(keys ...string) string {
	for _, k := range keys {
		if value := delegatedText(c.Args[k]); value != "" {
			if inner := delegatedText([]byte(value)); inner != "" {
				value = inner
			}
			return delegatedShort(value, 200)
		}
	}
	return ""
}

func delegatedAgyMetadata(b []byte, timers map[string]bool) map[string]delegatedTask {
	out := map[string]delegatedTask{}
	var pending []delegatedAgyCall
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		var step struct {
			Type, Status, Content, Error string
			ToolName                     string `json:"tool_name"`
			Created                      string `json:"created_at"`
			Input                        json.RawMessage
			ToolCalls                    []delegatedAgyCall `json:"tool_calls"`
		}
		if json.Unmarshal(line, &step) != nil {
			continue
		}
		switch step.Type {
		case "PLANNER_RESPONSE":
			pending = step.ToolCalls
			continue
		case "USER_INPUT":
			pending = nil
			continue
		case "GENERIC", "ERROR_MESSAGE":
		default:
			continue
		}
		var call delegatedAgyCall
		if len(pending) > 0 {
			call, pending = pending[0], pending[1:]
		}
		call.Name = cmp.Or(step.ToolName, call.Name)
		var args map[string]json.RawMessage
		if json.Unmarshal(step.Input, &args) == nil && args != nil {
			call.Args = args
		}
		id := cmp.Or(delegatedAgyID.FindString(string(step.Input)), delegatedAgyID.FindString(step.Content))
		if id == "" || call.Name == "" {
			continue
		}
		t := out[id]
		t.Command = cmp.Or(t.Command, call.arg("CommandLine", "command", "cmd"))
		t.Cwd = cmp.Or(t.Cwd, call.arg("Cwd", "cwd", "WorkingDirectory", "workdir"))
		t.Title = cmp.Or(t.Title, call.arg("Description", "description", "toolSummary"))
		switch {
		case step.Type == "ERROR_MESSAGE" || agyTurnFailure(call.Name, step.Content) != "":
			t.Status = "failed"
		case step.Status == "RUNNING" || step.Status == "BLOCKED" || step.Status == "WAITING_FOR_APPROVAL":
			t.Status = agyDelegatedState(step.Status)
		case step.Status == "DONE" && call.Name != "run_command":
			t.Status = "done"
		}
		if at := agyTime(step.Created); !at.IsZero() && t.Started == nil {
			t.Started = &at
		}
		for _, value := range []string{call.Name, t.Title, t.Command} {
			value = strings.ToLower(strings.TrimSpace(value))
			if value == "schedule" || strings.HasPrefix(value, "timer:") || strings.HasPrefix(value, "cron:") {
				timers[id] = true
			}
		}
		out[id] = t
	}
	return out
}
