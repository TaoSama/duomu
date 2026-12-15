package duomu

import (
	"cmp"
	"context"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	leaderProgressRoute = "/api/leader-progress/"
	leaderObserveEvery  = 4 * time.Second
	leaderObserverTTL   = 10 * time.Minute
)

type leaderObserveRequest struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	Session string `json:"session"`
	Digest  string `json:"digest"`
}

type leaderObserveReply struct {
	Version  int            `json:"version"`
	Progress leaderProgress `json:"progress"`
}

type leaderNodeProgress struct {
	mu    sync.Mutex
	panes map[leaderObserveRequest]*leaderNodeObserver
}

type leaderNodeObserver struct {
	mu       sync.Mutex
	seen     time.Time // protected by leaderNodeProgress.mu
	config   string
	project  string
	observer leaderClaudeObserver
}

func (s *Server) nodeLeaderProgress(w http.ResponseWriter, r *http.Request) {
	var req leaderObserveRequest
	if !decode(w, r, &req) {
		return
	}
	out := s.observeLeaderPane(r.Context(), r.PathValue("pane"), req)
	writeJSON(w, http.StatusOK, leaderObserveReply{Version: leaderProgressProtocol, Progress: out})
}

func (s *Server) observeLeaderPane(ctx context.Context, pane string, req leaderObserveRequest) leaderProgress {
	out := leaderProgress{State: "unavailable"}
	if req.Version != leaderProgressProtocol || !nameRe.MatchString(req.Name) || !leaderSessionID.MatchString(req.Session) || len(req.Digest) != 64 ||
		pane == "" || machineOf(pane) != "" {
		return out
	}
	var info struct {
		Agent Agent `json:"agent"`
	}
	if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &info); err != nil {
		if notFound(err) {
			if _, err := s.herdr.Pane(ctx, pane); notFound(err) {
				out.State = "gone"
			}
		}
		return out
	}
	if deref(info.Agent.Agent) != "claude" || deref(info.Agent.Name) != req.Name {
		return out
	}
	if a := info.Agent.Session; a != nil && a.Value != "" && sessionID(a.Kind, a.Value) != req.Session {
		return out
	}
	cache := s.leaderObservers.forRequest(req)
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.config == "" {
		cache.config, cache.project = s.locateLeaderClaude(ctx, pane, info.Agent, req)
	}
	if cache.config == "" {
		out.State = "waiting"
		return out
	}
	root, err := os.OpenRoot(cache.config)
	if err != nil {
		return out
	}
	defer root.Close()
	return cache.observer.observe(root, cache.project, req.Session, req.Digest)
}

func (p *leaderNodeProgress) forRequest(req leaderObserveRequest) *leaderNodeObserver {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for key, observer := range p.panes {
		if now.Sub(observer.seen) > leaderObserverTTL {
			delete(p.panes, key)
		}
	}
	if p.panes == nil {
		p.panes = map[leaderObserveRequest]*leaderNodeObserver{}
	}
	observer := p.panes[req]
	if observer == nil {
		observer = &leaderNodeObserver{}
		if len(p.panes) < leaderMaxWorkflows*leaderMaxWorkflows {
			p.panes[req] = observer
		}
	}
	observer.seen = now
	return observer
}

func (s *Server) locateLeaderClaude(ctx context.Context, pane string, a Agent, req leaderObserveRequest) (string, string) {
	home := s.home
	config := claudeRoot(home)
	if pi, err := s.herdr.PaneProcessInfo(ctx, pane); err == nil {
		for _, proc := range pi.ForegroundProcesses {
			launch := readLaunch(proc.PID)
			if launch == nil || explicitExternalSession("claude", launch.args) != req.Session {
				continue
			}
			home = cmp.Or(launch.env["HOME"], home)
			config = cmp.Or(launch.env["CLAUDE_CONFIG_DIR"], filepath.Join(home, ".claude"))
			break
		}
	}
	config, err := filepath.EvalSymlinks(expandTilde(config, home))
	if err != nil {
		return "", ""
	}
	root, err := os.OpenRoot(config)
	if err != nil {
		return "", ""
	}
	defer root.Close()
	if a.Session != nil && a.Session.Kind == "path" {
		path, resolveErr := filepath.EvalSymlinks(expandTilde(a.Session.Value, home))
		if rel, err := filepath.Rel(config, path); resolveErr == nil && err == nil {
			parts := strings.Split(rel, string(filepath.Separator))
			if len(parts) == 3 && parts[0] == "projects" && parts[2] == req.Session+".jsonl" {
				if st, err := root.Stat(rel); err == nil && st.Mode().IsRegular() {
					return config, filepath.Dir(rel)
				}
			}
		}
	}
	for _, path := range workspacePathSpellings(deref(a.Cwd), home) {
		slug := strings.Map(func(r rune) rune {
			if r <= unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
				return r
			}
			return '-'
		}, path)
		project := filepath.Join("projects", slug)
		if finfo, err := root.Stat(filepath.Join(project, req.Session+".jsonl")); err == nil && finfo.Mode().IsRegular() {
			return config, project
		}
	}
	return "", ""
}

func (sp *Super) tickLeaderProgressLocked(ctx context.Context) {
	if time.Since(sp.leaders.observeAt) < leaderObserveEvery {
		return
	}
	sp.leaders.observeAt = time.Now()
	for _, run := range sp.leaders.runs {
		if run.Primitive != "/ultracode" || run.NativeSession == "" || run.Pane == "" || run.SentAt.IsZero() || sp.leaders.observing[run.ID] ||
			leaderRevoked(run) || run.State == "completed" || run.Progress.State == "gone" {
			continue
		}
		sp.leaders.observing[run.ID] = true
		go sp.observeLeader(ctx, run)
	}
}

func (sp *Super) observeLeader(parent context.Context, run leaderRun) {
	ctx, cancel := context.WithTimeout(parent, leaderObserveEvery)
	defer cancel()
	local, machine := split(run.Pane)
	req := leaderObserveRequest{
		Version: leaderProgressProtocol, Name: run.Name, Session: run.NativeSession,
		Digest: hashToken(strings.TrimSpace(run.Native)),
	}
	out := leaderProgress{State: "unavailable"}
	if machine == "" {
		out = sp.s.observeLeaderPane(ctx, local, req)
	} else if client, err := sp.s.herdr.Client(machine); err == nil {
		var reply leaderObserveReply
		path := leaderProgressRoute + url.PathEscape(local)
		if err := nodeJSON(ctx, client, http.MethodPost, path, req, &reply); err == nil && reply.Version == leaderProgressProtocol {
			out = reply.Progress
		}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	delete(sp.leaders.observing, run.ID)
	current := sp.leaders.runs[run.ID]
	if current.Pane != run.Pane || current.NativeSession != run.NativeSession || leaderRevoked(current) || current.State == "completed" {
		return
	}
	out = mergeLeaderProgress(current.Progress, out)
	if reflect.DeepEqual(current.Progress, out) {
		return
	}
	if out.State == "observed" && !reflect.DeepEqual(current.Progress.Runs, out.Runs) {
		out.Observed = time.Now()
	}
	current.Progress = out
	var op *leaderOp
	if current.State == "waiting_human" && out.State == "observed" && len(out.Runs) != 0 {
		current.DecisionFrom = "running"
	}
	if out.State == "observed" && len(out.Runs) != 0 && (current.State == "activating" || current.State == "uncertain") {
		current.State, current.Evidence = "running", "Claude 已启动原生工作流"
		op = &leaderOp{Actor: current.ID, Request: "native", Action: "native", State: "confirmed", Receipt: current.Evidence}
	}
	if err := sp.saveLeaderLocked(&current, op); err != nil {
		log.Printf("save Leader workflow progress %s: %v", run.ID, err)
	}
}

// On an unavailable node or during incremental reconstruction, keep the last
// known structured facts, and continue to label them with their original time.
func mergeLeaderProgress(prev, next leaderProgress) leaderProgress {
	next.Observed = prev.Observed
	if len(next.Runs) > leaderMaxWorkflows {
		next.State, next.Runs = "unavailable", nil
	}
	switch next.State {
	case "observed", "waiting", "binding", "unavailable", "gone":
	default:
		next.State, next.Runs = "unavailable", nil
	}
	old := make(map[string]leaderWorkflowProgress, len(prev.Runs))
	for _, run := range prev.Runs {
		old[run.Run] = run
	}
	valid := make([]leaderWorkflowProgress, 0, len(next.Runs)+len(prev.Runs))
	seen := map[string]bool{}
	for _, run := range next.Runs {
		if seen[run.Run] || !validLeaderProgress(run) {
			continue
		}
		seen[run.Run] = true
		if before, ok := old[run.Run]; ok && (before.Total != nil && run.Total == nil || run.Partial && before.Started > run.Started) {
			run = before
		}
		valid = append(valid, run)
	}
	for _, run := range prev.Runs {
		if !seen[run.Run] && len(valid) < leaderMaxWorkflows {
			valid = append(valid, run)
		}
	}
	if len(valid) == 0 {
		valid = nil
	}
	next.Runs = valid
	return next
}

func validLeaderProgress(run leaderWorkflowProgress) bool {
	switch run.State {
	case "running", "completed", "failed", "cancelled", "canceled":
	default:
		return false
	}
	return leaderWorkflowID.MatchString(run.Run) && run.Started >= 0 && run.Started <= leaderMaxAttempts &&
		run.Completed >= 0 && run.Failed >= 0 && run.Failed <= run.Started && run.Completed <= run.Started-run.Failed &&
		(run.Total == nil || *run.Total >= run.Started && *run.Total <= leaderMaxAttempts)
}
