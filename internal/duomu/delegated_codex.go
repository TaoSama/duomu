package duomu

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type codexDelegatedMeta struct {
	ID, Cwd, Timestamp string
	Parent             string `json:"parent_thread_id"`
	Source             struct {
		Subagent struct {
			Spawn struct {
				Parent   string `json:"parent_thread_id"`
				Nickname string `json:"agent_nickname"`
				Role     string `json:"agent_role"`
			} `json:"thread_spawn"`
		}
	}
}

func (s *Server) delegatedCodex(ctx context.Context, d delegatedScope, now time.Time) []delegatedTask {
	var tasks []delegatedTask
	seen := map[string]bool{}
	for _, dir := range s.codexRoots() {
		dir = realDir(dir)
		if dir == "" {
			continue
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			continue
		}
		appendTask := func(t delegatedTask) {
			if !seen[t.ID] {
				tasks = append(tasks, t)
				seen[t.ID] = true
			}
		}
		if !scanCodexDelegatedDB(ctx, root, d.session, now, appendTask) {
			scanCodexDelegatedRecent(ctx, root, d.session, now, appendTask)
		}
		parent := d.path
		if parent == "" {
			parent = codexSessionLogInRoots([]string{dir}, d.session)
		}
		if rel := delegatedCodexPath(dir, parent); rel != "" {
			for _, t := range s.delegated.codex.read(root, rel, codexBackgroundTasks) {
				if t.Started != nil {
					t.start(*t.Started, now)
				}
				appendTask(t)
			}
		}
		root.Close()
	}
	return tasks
}

func delegatedCodexPath(root, path string) string {
	rel := delegatedRelative(root, path)
	if (strings.HasPrefix(rel, "sessions"+string(filepath.Separator)) ||
		strings.HasPrefix(rel, "archived_sessions"+string(filepath.Separator))) &&
		strings.HasSuffix(strings.TrimSuffix(rel, codexZstSuffix), ".jsonl") {
		return rel
	}
	return ""
}

func scanCodexDelegatedDB(ctx context.Context, root *os.Root, parent string, now time.Time, add func(delegatedTask)) bool {
	paths, err := filepath.Glob(filepath.Join(root.Name(), "state_*.sqlite"))
	if err != nil {
		return false
	}
	path := newestCodexStateDB(paths)
	if path == "" {
		return false
	}
	if _, err := delegatedLstat(root, filepath.Base(path)); err != nil {
		return false
	}
	db, err := delegatedDB(path)
	if err != nil {
		return false
	}
	defer db.Close()

	// Prefer the edge index. Older stores embed the same relationship in
	// threads.source. The rollout fallback covers sessions without an index.
	rows, err := db.QueryContext(ctx, `SELECT t.id,COALESCE(t.rollout_path,''),COALESCE(t.title,''),COALESCE(t.cwd,''),t.created_at,t.updated_at,COALESCE(e.status,'')
		FROM thread_spawn_edges e JOIN threads t ON t.id = e.child_thread_id
		WHERE e.parent_thread_id = ? ORDER BY t.updated_at DESC LIMIT ?`, parent, delegatedMaxTasks)
	if err != nil {
		rows, err = db.QueryContext(ctx, `SELECT id,COALESCE(rollout_path,''),COALESCE(title,''),COALESCE(cwd,''),created_at,updated_at,''
			FROM threads WHERE json_extract(CASE WHEN json_valid(source) THEN source ELSE '{}' END,'$.subagent.thread_spawn.parent_thread_id') = ?
			ORDER BY updated_at DESC LIMIT ?`, parent, delegatedMaxTasks)
	}
	if err != nil {
		return false
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var id, path, title, cwd, edge string
		var created, updated int64
		if err := rows.Scan(&id, &path, &title, &cwd, &created, &updated, &edge); err != nil || id == parent || !delegatedComponent.MatchString(id) {
			continue
		}
		found = true
		t := delegatedTask{ID: "codex-" + id, Source: "codex_agent", Title: cmp.Or(delegatedShort(title, 160), id), Cwd: delegatedShort(cwd, 200), Status: "done", LogReason: "log_pending", Updated: time.Unix(updated, 0)}
		if rel := delegatedCodexPath(root.Name(), path); rel != "" {
			setCodexDelegatedLog(root, rel, &t, now)
		}
		if edge == "closed" && t.Status == "running" {
			t.Status = "done"
		}
		t.start(time.Unix(created, 0), now)
		add(t)
	}
	if found {
		return true
	}
	var exists int
	return db.QueryRowContext(ctx, `SELECT 1 FROM threads WHERE id=?`, parent).Scan(&exists) == nil
}

func scanCodexDelegatedRecent(ctx context.Context, root *os.Root, parent string, now time.Time, add func(delegatedTask)) {
	checked := 0
	for day := 0; day < 7; day++ {
		dir := filepath.Join("sessions", now.AddDate(0, 0, -day).Format("2006/01/02"))
		entries := delegatedEntries(root, dir)
		for _, entry := range slices.Backward(entries) {
			if ctx.Err() != nil || checked >= 256 {
				return
			}
			if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), "rollout-") || !strings.HasSuffix(entry.Name(), ".jsonl") {
				continue
			}
			checked++
			rel := filepath.Join(dir, entry.Name())
			meta := delegatedCodexMeta(root, rel)
			spawn := meta.Source.Subagent.Spawn
			if cmp.Or(meta.Parent, spawn.Parent) != parent || meta.ID == parent || !delegatedComponent.MatchString(meta.ID) {
				continue
			}
			t := delegatedTask{ID: "codex-" + meta.ID, Source: "codex_agent", Title: cmp.Or(delegatedShort(spawn.Nickname, 160), delegatedShort(spawn.Role, 160), meta.ID), Cwd: delegatedShort(meta.Cwd, 200), Status: "done", LogReason: "log_pending"}
			setCodexDelegatedLog(root, rel, &t, now)
			at, _ := time.Parse(time.RFC3339Nano, meta.Timestamp)
			t.start(at, now)
			add(t)
		}
	}
}

func delegatedCodexMeta(root *os.Root, path string) codexDelegatedMeta {
	var b []byte
	if compressedCodex(path, "codex") {
		f, _, err := openDelegatedFile(root, path)
		if err != nil {
			return codexDelegatedMeta{}
		}
		defer f.Close()
		decoder, err := openCodexDecoder(f)
		if err != nil {
			return codexDelegatedMeta{}
		}
		defer decoder.Close()
		b, err = io.ReadAll(io.LimitReader(decoder, 32<<10))
		if err != nil {
			return codexDelegatedMeta{}
		}
	} else {
		b, _ = delegatedRead(root, path, 32<<10, false)
	}
	line, _, _ := bytes.Cut(b, []byte{'\n'})
	var row struct {
		Type    string
		Payload codexDelegatedMeta
	}
	if json.Unmarshal(line, &row) != nil || row.Type != "session_meta" {
		return codexDelegatedMeta{}
	}
	return row.Payload
}

func setCodexDelegatedLog(root *os.Root, path string, t *delegatedTask, now time.Time) {
	// A stale database path must never serve the rollout of another thread.
	if _, err := delegatedLstat(root, path); os.IsNotExist(err) && !compressedCodex(path, "codex") {
		path += codexZstSuffix
	}
	meta := delegatedCodexMeta(root, path)
	if meta.ID != strings.TrimPrefix(t.ID, "codex-") {
		return
	}
	t.attachLog(root, path, "codex")
	if compressedCodex(path, "codex") {
		return
	}
	b, at := delegatedRead(root, path, delegatedMaxTail, true)
	// Use the same turn boundaries as the desktop status, within the tail budget.
	started, ended := codexTurnMarkers(b)
	switch {
	case started > ended && now.Sub(at) <= codexRunningAge:
		t.Status = "running"
	case ended >= 0 && bytes.HasPrefix(b[ended:], []byte(`"type":"turn_aborted"`)):
		t.Status = "failed"
	}
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		var row struct {
			Type    string
			Payload struct{ Type string }
		}
		if json.Unmarshal(line, &row) != nil || row.Type != "event_msg" {
			continue
		}
		switch row.Payload.Type {
		case "approval_requested":
			t.Status = "blocked"
		case "task_started":
			if now.Sub(at) <= codexRunningAge {
				t.Status = "running"
			}
		case "task_complete":
			t.Status = "done"
		case "turn_aborted", "error":
			t.Status = "failed"
		}
	}
}

var codexBackgroundID = regexp.MustCompile(`(?i)process running with session ID ([0-9]+)`)

func codexBackgroundTasks(b []byte, updated time.Time) []delegatedTask {
	type call struct {
		name, command, session string
		at                     time.Time
	}
	calls := map[string]call{}
	tasks := map[string]delegatedTask{}
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		var row struct {
			Type, Timestamp string
			Payload         struct {
				Type, Name, Arguments, Output string
				CallID                        string `json:"call_id"`
			}
		}
		if json.Unmarshal(line, &row) != nil || row.Type != "response_item" {
			continue
		}
		p := row.Payload
		if p.Type == "function_call" && (p.Name == "exec_command" || p.Name == "write_stdin") {
			var args struct {
				Cmd     string
				Session json.RawMessage `json:"session_id"`
			}
			if json.Unmarshal([]byte(p.Arguments), &args) != nil {
				continue
			}
			at, _ := time.Parse(time.RFC3339Nano, row.Timestamp)
			calls[p.CallID] = call{p.Name, delegatedShort(args.Cmd, 200), strings.Trim(string(args.Session), `"`), at}
			continue
		}
		c, ok := calls[p.CallID]
		if !ok || p.Type != "function_call_output" {
			continue
		}
		id := c.session
		match := codexBackgroundID.FindStringSubmatch(p.Output)
		if len(match) > 0 {
			id = match[1]
		}
		if !delegatedComponent.MatchString(id) {
			continue
		}
		t := tasks[id]
		if t.ID == "" && len(match) == 0 {
			continue
		}
		if t.ID == "" {
			t = delegatedTask{ID: "exec-" + id, Source: "codex_command", Title: cmp.Or(c.command, id), Command: c.command, LogReason: "in_process_no_log"}
		}
		at, _ := time.Parse(time.RFC3339Nano, row.Timestamp)
		t.Updated = updated
		if !at.IsZero() {
			t.Updated = at
		}
		if len(match) > 0 {
			t.Status = "running"
		} else if exit := delegatedLastExit([]byte(p.Output)); len(exit) > 0 {
			t.Status = "done"
			if string(exit[1]) != "0" {
				t.Status = "failed"
			}
		}
		if t.Started == nil && !c.at.IsZero() {
			t.Started = &c.at
		}
		tasks[id] = t
	}
	out := make([]delegatedTask, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, t)
	}
	return out
}
