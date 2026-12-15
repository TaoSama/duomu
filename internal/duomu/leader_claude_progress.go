package duomu

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	leaderProgressProtocol = 1
	leaderLogReadLimit     = 512 << 10
	leaderSummaryLimit     = 32 << 20
	leaderMaxWorkflows     = 16
	leaderMaxAttempts      = 2048
)

var (
	leaderSessionID  = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
	leaderWorkflowID = regexp.MustCompile(`^wf_[a-zA-Z0-9-]{1,80}$`)
	leaderAttemptID  = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,96}$`)
)

type leaderWorkflowProgress struct {
	Run       string `json:"run"`
	State     string `json:"state"`
	Started   int    `json:"started"`
	Completed int    `json:"completed"`
	Failed    int    `json:"failed"`
	Total     *int   `json:"total,omitempty"`
	Partial   bool   `json:"partial,omitempty"`
}

type leaderProgress struct {
	Runs     []leaderWorkflowProgress `json:"runs,omitempty"`
	State    string                   `json:"state,omitempty"`
	Observed time.Time                `json:"observed_at"`
}

type leaderLogCursor struct {
	info   os.FileInfo
	offset int64
	tail   [32]byte
	skip   bool
}

func (c *leaderLogCursor) read(root *os.Root, path string, reset func(), apply func([]byte)) (bool, error) {
	info, err := root.Stat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("unsupported workflow log type")
	}
	f, err := root.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if c.info != nil && (!os.SameFile(c.info, info) || info.Size() < c.offset || c.tail != leaderBookmark(f, c.offset)) {
		*c = leaderLogCursor{}
		reset()
	}
	c.info = info
	size := min(leaderLogReadLimit, max(0, info.Size()-c.offset))
	if size == 0 {
		return false, nil
	}
	b := make([]byte, size)
	n, err := f.ReadAt(b, c.offset)
	if err != nil && err != io.EOF {
		return false, err
	}
	b = b[:n]
	last := bytes.LastIndexByte(b, '\n')
	if last < 0 {
		// A short final line may be in the middle of a write. Leave it for
		// the next read. Skip over overlong lines incrementally.
		if n == leaderLogReadLimit {
			c.skip = true
			c.offset += int64(n)
			c.tail = leaderBookmark(f, c.offset)
		}
		return c.skip, nil
	}
	partial := c.skip || info.Size()-c.offset > leaderLogReadLimit
	for line := range bytes.SplitSeq(b[:last], []byte{'\n'}) {
		if c.skip {
			c.skip = false
		} else {
			apply(line)
		}
	}
	c.offset += int64(last + 1)
	c.tail = leaderBookmark(f, c.offset)
	return partial, nil
}

func leaderBookmark(f *os.File, offset int64) [32]byte {
	size := min(64, offset)
	var tail [64]byte
	if _, err := f.ReadAt(tail[:size], offset-size); err != nil {
		return [32]byte{}
	}
	return sha256.Sum256(tail[:size])
}

type leaderJournalEntry struct {
	Type    string          `json:"type"`
	Key     string          `json:"key"`
	Agent   string          `json:"agentId"`
	Phase   string          `json:"phase"`
	Attempt int             `json:"attempt"`
	Result  json.RawMessage `json:"result"`
}

type leaderAttemptKey struct {
	item, agent string
	attempt     int
}

type leaderJournal struct {
	cursor    leaderLogCursor
	attempts  map[leaderAttemptKey]string
	latest    map[string]leaderAttemptKey
	completed int
	failed    int
	partial   bool
	launched  bool
	last      leaderWorkflowProgress
}

func (j *leaderJournal) count(state string, delta int) {
	switch state {
	case "result":
		j.completed += delta
	case "failed":
		j.failed += delta
	}
}

func (j *leaderJournal) apply(root *os.Root, dir string, line []byte) {
	var row leaderJournalEntry
	if err := json.Unmarshal(line, &row); err != nil {
		if len(bytes.TrimSpace(line)) > 0 {
			j.partial = true
		}
		return
	}
	switch row.Type {
	case "launched":
		j.launched = true
		return
	case "started", "result", "failed":
	default:
		j.partial = true
		return
	}
	if row.Key == "" || len(row.Key) > 256 || !leaderAttemptID.MatchString(row.Agent) || row.Attempt < 0 {
		j.partial = true
		return
	}
	key := leaderAttemptKey{row.Key, row.Agent, row.Attempt}
	if existing, ok := j.attempts[key]; ok {
		if row.Type == "failed" || existing == "started" && row.Type == "result" && len(row.Result) > 0 && string(row.Result) != "null" {
			j.attempts[key] = row.Type
			if j.latest[row.Key] == key {
				j.count(existing, -1)
				j.count(row.Type, 1)
			}
		}
		return
	}
	if row.Type != "started" || len(j.attempts) >= leaderMaxAttempts {
		j.partial = true
		return
	}
	var meta struct {
		Type  string `json:"agentType"`
		Phase string `json:"workflowPhase"`
	}
	metaErr := readLeaderJSON(root, filepath.Join(dir, "agent-"+row.Agent+".meta.json"), 8<<10, &meta)
	if metaErr == nil && (meta.Type != "workflow-subagent" || meta.Phase != "" && row.Phase != "" && meta.Phase != row.Phase) {
		j.partial = true
		return
	}
	if metaErr != nil && !os.IsNotExist(metaErr) {
		j.partial = true
	}
	j.attempts[key] = "started"
	if previous, seen := j.latest[row.Key]; !seen || previous.attempt <= row.Attempt {
		if seen {
			j.count(j.attempts[previous], -1)
		}
		j.latest[row.Key] = key
	}
}

func (j *leaderJournal) scan(root *os.Root, session, id string) leaderWorkflowProgress {
	if j.last.Total != nil && !j.last.Partial {
		return j.last
	}
	dir := filepath.Join(session, "subagents", "workflows", id)
	reset := func() {
		j.attempts = map[leaderAttemptKey]string{}
		j.latest = map[string]leaderAttemptKey{}
		j.completed, j.failed = 0, 0
		j.partial, j.launched = false, false
	}
	if j.attempts == nil {
		reset()
	}
	part, err := j.cursor.read(root, filepath.Join(dir, "journal.jsonl"), reset, func(line []byte) { j.apply(root, dir, line) })
	summary, ok := leaderWorkflowSummary(root, session, id)
	if ok {
		j.last = summary
		return summary
	}
	prev := j.last
	view := leaderWorkflowProgress{
		Run: id, State: "running", Started: len(j.latest), Completed: j.completed, Failed: j.failed,
		Partial: j.partial || part || err != nil,
	}
	if view.Partial && (prev.Total != nil || prev.Started > view.Started) {
		prev.Partial = true
		view = prev
	}
	j.last = view
	return view
}

func readLeaderJSON(root *os.Root, path string, limit int64, out any) error {
	info, err := root.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return fmt.Errorf("unsupported workflow file")
	}
	f, err := root.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > limit {
		return fmt.Errorf("workflow file too large")
	}
	return json.Unmarshal(data, out)
}

func leaderWorkflowSummary(root *os.Root, session, id string) (leaderWorkflowProgress, bool) {
	summary, err := readLeaderSummary(root, filepath.Join(session, "workflows", id+".json"))
	if err != nil || summary.ID != id {
		return leaderWorkflowProgress{}, false
	}
	switch summary.State {
	case "completed", "failed", "cancelled", "canceled":
	default:
		return leaderWorkflowProgress{}, false
	}
	view := leaderWorkflowProgress{Run: id, State: summary.State}
	type outcome struct {
		attempt int
		state   string
	}
	items := map[[2]int]outcome{}
	for _, item := range summary.Items {
		if item.Type == "workflow_phase" {
			continue
		}
		if item.Type != "workflow_agent" || item.Index == nil || item.Phase == nil || item.Attempt < 0 ||
			!leaderAttemptID.MatchString(item.Agent) {
			return leaderWorkflowProgress{}, false
		}
		key := [2]int{*item.Phase, *item.Index}
		if existing, ok := items[key]; ok && existing.attempt == item.Attempt && existing.state != item.State {
			return leaderWorkflowProgress{}, false
		}
		if previous, ok := items[key]; !ok || previous.attempt <= item.Attempt {
			items[key] = outcome{item.Attempt, item.State}
		}
	}
	for _, item := range items {
		switch item.state {
		case "done":
			view.Completed++
		case "error", "failed":
			view.Failed++
		case "queued", "running", "cancelled", "canceled":
		default:
			return leaderWorkflowProgress{}, false
		}
		if item.state != "queued" {
			view.Started++
		}
	}
	if len(items) == 0 {
		return leaderWorkflowProgress{}, false
	}
	total := len(items)
	view.Total = &total
	return view, true
}

type leaderParentLog struct {
	cursor  leaderLogCursor
	seen    bool
	turn    bool
	tools   map[string]bool
	bound   map[string]bool
	partial bool
}

func (p *leaderParentLog) apply(line []byte, session, promptHash string) {
	var row struct {
		Type      string `json:"type"`
		Session   string `json:"sessionId"`
		Sidechain bool   `json:"isSidechain"`
		Meta      bool   `json:"isMeta"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Result json.RawMessage `json:"toolUseResult"`
	}
	if err := json.Unmarshal(line, &row); err != nil || row.Session != session || row.Sidechain || row.Meta {
		return
	}
	var parts []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Text string `json:"text"`
		Tool string `json:"tool_use_id"`
	}
	var text string
	if err := json.Unmarshal(row.Message.Content, &text); err != nil {
		if err := json.Unmarshal(row.Message.Content, &parts); err != nil {
			return
		}
		if len(parts) == 1 && parts[0].Type == "text" {
			text = parts[0].Text
		}
	}
	if row.Type == "user" {
		if text != "" {
			p.turn = !p.seen && hashToken(strings.TrimSpace(text)) == promptHash
			p.seen = p.seen || p.turn
		}
		for _, part := range parts {
			if part.Type == "tool_result" && p.tools[part.Tool] {
				delete(p.tools, part.Tool)
				var result struct {
					Run string `json:"runId"`
				}
				if json.Unmarshal(row.Result, &result) == nil && leaderWorkflowID.MatchString(result.Run) && len(p.bound) < leaderMaxWorkflows {
					p.bound[result.Run] = true
				}
			}
		}
	} else if row.Type == "assistant" && p.turn {
		for _, part := range parts {
			if part.Type == "tool_use" && part.Name == "Workflow" && part.ID != "" && len(p.tools) < leaderMaxWorkflows {
				p.tools[part.ID] = true
			}
		}
	}
}

type leaderClaudeObserver struct {
	parent   leaderParentLog
	journals map[string]*leaderJournal
}

func (o *leaderClaudeObserver) observe(root *os.Root, project, session, digest string) leaderProgress {
	out := leaderProgress{State: "waiting"}
	path := filepath.Join(project, session)
	reset := func() {
		o.parent.tools = map[string]bool{}
		o.parent.bound = map[string]bool{}
		o.parent.seen, o.parent.turn = false, false
	}
	if o.parent.tools == nil {
		reset()
	}
	partial, err := o.parent.cursor.read(root, path+".jsonl", reset, func(line []byte) { o.parent.apply(line, session, digest) })
	o.parent.partial = partial || err != nil
	if err != nil {
		out.State = "unavailable"
		return out
	}
	if !o.parent.seen {
		return out
	}
	if o.journals == nil {
		o.journals = map[string]*leaderJournal{}
	}
	var candidates []string
	if len(o.parent.tools) > 0 {
		dir := filepath.Join(path, "subagents", "workflows")
		if f, err := root.Open(dir); err == nil {
			list, err := f.ReadDir(leaderMaxWorkflows + 1)
			f.Close()
			if (err == nil || err == io.EOF) && len(list) <= leaderMaxWorkflows {
				for _, item := range list {
					if item.IsDir() && leaderWorkflowID.MatchString(item.Name()) && !o.parent.bound[item.Name()] {
						candidates = append(candidates, item.Name())
					}
				}
			}
		}
	}
	ids := make([]string, 0, len(o.parent.bound)+1)
	for id := range o.parent.bound {
		ids = append(ids, id)
	}
	// This session was created with a fresh ID. While an exact parent Workflow
	// call is pending, a single unmatched journal can be correlated live.
	live := ""
	if len(o.parent.tools) == 1 && len(candidates) == 1 && !o.parent.partial {
		live = candidates[0]
		ids = append(ids, live)
	} else if len(o.parent.tools) > 0 && len(candidates) > 0 {
		out.State = "binding"
	}
	sort.Strings(ids)
	for _, id := range ids {
		j := o.journals[id]
		if j == nil {
			j = &leaderJournal{}
			o.journals[id] = j
		}
		view := j.scan(root, path, id)
		if id == live && !j.launched && view.Total == nil {
			continue
		}
		out.Runs = append(out.Runs, view)
	}
	if len(out.Runs) > 0 && out.State != "binding" {
		out.State = "observed"
	}
	return out
}
