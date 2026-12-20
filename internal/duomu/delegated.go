package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	delegatedPath     = "/api/delegated"
	delegatedLogPath  = "/api/delegated/log"
	delegatedMaxTasks = 30
	delegatedInterval = 3 * time.Second
)

var delegatedComponent = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
var delegatedTaskID = regexp.MustCompile(`^(task-[0-9]+|(?:subagent|claude|workflow|codex|exec|proc)-[a-zA-Z0-9_-]{1,128})$`)

type delegatedScope struct {
	kind, session, pane, path, cwd, config string
}

type delegatedTask struct {
	ID                 string     `json:"id"`
	Source             string     `json:"source"`
	Title              string     `json:"title"`
	Status             string     `json:"status"`
	StatusNote         string     `json:"status_note,omitempty"`
	Command            string     `json:"command,omitempty"`
	Cwd                string     `json:"cwd,omitempty"`
	PID                int        `json:"pid,omitempty"`
	Updated            time.Time  `json:"updated_at"`
	Started            *time.Time `json:"started_at,omitempty"`
	Duration           int64      `json:"duration_ms,omitempty"`
	HasLog             bool       `json:"has_log"`
	Size               int64      `json:"log_size,omitempty"`
	LogReason          string     `json:"log_reason,omitempty"`
	root, path, format string
}

type delegatedList struct {
	Tasks    []delegatedTask `json:"tasks"`
	Rev      string          `json:"rev"`
	Observed time.Time       `json:"observed_at"`
}

func supportedDelegated(kind string) bool {
	return kind == "claude" || kind == "codex" || kind == "agy"
}

// Resolve the current parent independently of client-supplied session hints.
func (s *Server) resolveDelegated(ctx context.Context, q url.Values) (delegatedScope, int) {
	var d delegatedScope
	switch {
	case q.Get("pane") != "" && q.Get("external") == "":
		d.pane = q.Get("pane")
		var info struct {
			Agent agentDetail `json:"agent"`
		}
		if s.herdr == nil || s.herdr.Call(ctx, "agent.get", map[string]any{"target": d.pane}, &info) != nil {
			return d, http.StatusNotFound
		}
		d.kind, d.cwd = externalKinds[deref(info.Agent.Agent)], deref(info.Agent.Cwd)
		if !s.ordinaryDelegatedPane(d.pane, d.cwd) {
			return d, http.StatusNotFound
		}
		d.session = s.paneSessionOf(ctx, d.pane, Agent{
			Agent: info.Agent.Agent, Cwd: info.Agent.Cwd, Session: info.Agent.Session,
			TerminalTitle: cmp.Or(info.Agent.TerminalTitleStripped, info.Agent.TerminalTitle),
		})
		if info.Agent.Session != nil && info.Agent.Session.Kind == "path" {
			d.path = info.Agent.Session.Value
			if d.kind == "claude" {
				d.session = strings.TrimSuffix(filepath.Base(d.path), ".jsonl")
			}
		}
	case q.Get("external") != "" && q.Get("pane") == "":
		e := s.viewableByID(q.Get("external"))
		if e == nil || !s.ordinaryExternalTranscript(e) {
			return d, http.StatusNotFound
		}
		d.kind, d.session, d.path, d.cwd = e.Kind, e.Session, e.path, s.expand(e.Cwd)
		d.config = s.expand(e.launchEnv("CLAUDE_CONFIG_DIR"))
	default:
		return d, http.StatusBadRequest
	}
	if k := q.Get("kind"); k != "" && externalKinds[k] != d.kind {
		return d, http.StatusConflict
	}
	if id := q.Get("session"); id != "" && id != d.session {
		return d, http.StatusConflict
	}
	if !delegatedComponent.MatchString(d.session) {
		d.session = ""
	}
	return d, http.StatusOK
}

func (s *Server) ordinaryDelegatedPane(pane, cwd string) bool {
	return cwd != "" && !s.isWorkbenchRouterDir(cwd) && !s.privateWorkbenchPane(pane)
}

func (s *Server) serveDelegated(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	logRequest := r.URL.Path == delegatedLogPath
	if logRequest && !delegatedTaskID.MatchString(q.Get("task")) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid task"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	d, status := s.resolveDelegated(ctx, q)
	if status != http.StatusOK {
		writeJSON(w, status, map[string]string{"error": "session unavailable"})
		return
	}
	list := s.discoverDelegated(ctx, d)
	if ctx.Err() != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "session temporarily unavailable"})
		return
	}
	if !logRequest {
		writeJSON(w, http.StatusOK, list)
		return
	}
	for _, task := range list.Tasks {
		if task.ID == q.Get("task") {
			serveDelegatedLog(ctx, w, q, task)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "task unavailable"})
}

type delegatedCache struct {
	sync.Mutex
	rows map[delegatedScope]delegatedList
}

func (s *Server) cachedDelegated(ctx context.Context, d delegatedScope) delegatedList {
	c := &s.delegated
	c.Lock()
	cached, ok := c.rows[d]
	c.Unlock()
	if ok && time.Since(cached.Observed) < 2*time.Second {
		return cached
	}
	list := s.discoverDelegated(ctx, d)
	if ctx.Err() == nil {
		c.Lock()
		if len(c.rows) >= 128 || c.rows == nil {
			c.rows = make(map[delegatedScope]delegatedList)
		}
		c.rows[d] = list
		c.Unlock()
	}
	return list
}

func (s *Server) discoverDelegated(ctx context.Context, d delegatedScope) delegatedList {
	now := time.Now()
	list := delegatedList{Observed: now, Tasks: []delegatedTask{}}
	var tasks []delegatedTask
	if delegatedComponent.MatchString(d.session) {
		switch d.kind {
		case "agy":
			tasks = s.delegatedAgy(ctx, d.session, now)
		case "claude":
			tasks = s.delegatedClaude(d, now)
		case "codex":
			tasks = s.delegatedCodex(ctx, d, now)
		}
	}
	if d.pane != "" && supportedDelegated(d.kind) {
		tasks = s.delegatedProcs(ctx, d, tasks, now)
	}
	rank := map[string]int{"blocked": 0, "running": 1, "failed": 2, "done": 3}
	slices.SortFunc(tasks, func(a, b delegatedTask) int {
		return cmp.Or(cmp.Compare(rank[a.Status], rank[b.Status]), b.Updated.Compare(a.Updated), cmp.Compare(a.ID, b.ID))
	})
	h := fnv.New64a()
	for _, t := range tasks {
		list.Tasks = append(list.Tasks, t)
		at := t.Updated.UnixNano()
		if t.Source == "process" {
			at = 0
		}
		fmt.Fprintf(h, "%s:%s:%d:%d:%v:%s;", t.ID, t.Status, t.Size, at, t.HasLog, t.Title)
		if len(list.Tasks) == delegatedMaxTasks {
			break
		}
	}
	list.Rev = fmt.Sprintf("%x", h.Sum64())
	return list
}

type delegatedSignal struct {
	next  time.Time
	scope delegatedScope
	rev   string
}

func (d *delegatedSignal) update(ctx context.Context, s *Server, scope delegatedScope) string {
	if scope != d.scope || time.Now().After(d.next) {
		if scope != d.scope {
			d.scope, d.rev = scope, ""
		}
		scan, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		list := s.cachedDelegated(scan, scope)
		if scan.Err() == nil {
			d.rev = list.Rev
		}
		d.next = time.Now().Add(delegatedInterval)
	}
	return d.rev
}

func delegatedShort(s string, n int) string {
	return strings.ToValidUTF8(strings.TrimSpace(s[:min(len(s), n)]), "")
}

func delegatedEntries(root *os.Root, dir string) []fs.DirEntry {
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return nil
	}
	return entries
}

func delegatedRelative(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err == nil && rel != "." && filepath.IsLocal(rel) {
		return rel
	}
	return ""
}

func (t *delegatedTask) attachLog(root *os.Root, path, format string) {
	info, err := delegatedLstat(root, path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	t.root, t.path, t.format = root.Name(), path, format
	t.HasLog, t.Size, t.LogReason = info.Size() > 0, info.Size(), "log_pending"
	if t.HasLog {
		t.LogReason = ""
	}
	if info.ModTime().After(t.Updated) {
		t.Updated = info.ModTime()
	}
}

func (t *delegatedTask) start(at, now time.Time) {
	if at.IsZero() {
		return
	}
	t.Started = &at
	end := t.Updated
	if t.Status == "running" {
		end = now
	}
	t.Duration = max(0, end.Sub(at).Milliseconds())
}

func delegatedText(data json.RawMessage) string {
	var s string
	if json.Unmarshal(data, &s) == nil {
		return s
	}
	return ""
}
