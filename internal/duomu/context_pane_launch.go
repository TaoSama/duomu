package duomu

import (
	"cmp"
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// herdr's foreground lookup is more expensive than checking the same process
// is still alive. A session change, process exit, or timeout rechecks the pane.
const contextLaunchTTL = 20 * time.Second

var (
	readPaneLaunch   = readLaunch
	contextLaunchGen atomic.Uint64
)

type contextLaunch struct {
	gen           uint64
	pid           int
	kind, session string
	at            time.Time
	launch        *procLaunch
}

func (s *Server) paneLaunch(ctx context.Context, pane, kind, session string) *procLaunch {
	if pane == "" || (kind != "claude" && kind != "codex") {
		return nil
	}
	if cached, ok := s.contextLaunches.Load(pane); ok {
		e := cached.(contextLaunch)
		if e.launch != nil && e.kind == kind && (session == "" || e.session == session) && time.Since(e.at) < contextLaunchTTL && alive(e.pid) {
			return e.launch
		}
	}
	gen := contextLaunchGen.Add(1)
	placeholder := contextLaunch{gen: gen}
	s.claimPaneLaunchGen(pane, placeholder)
	published := false
	defer func() {
		if !published {
			s.contextLaunches.CompareAndDelete(pane, placeholder)
		}
	}()
	matches, err := s.paneForeground(ctx, pane, kind)
	if err != nil || len(matches) == 0 {
		return nil
	}
	var processes map[int]*proc
	if len(matches) > 1 {
		processes, err = listProcsContext(ctx)
		if err != nil {
			return nil
		}
	}
	p := outerForeground(matches, processes)
	if p == nil {
		return nil
	}
	launch := readPaneLaunch(p.pid)
	if launch == nil {
		return &procLaunch{args: foregroundArgs(p.args)}
	}
	if len(launch.args) == 0 {
		launch.args = foregroundArgs(p.args)
	}
	if launch.env == nil {
		return launch
	}
	// The cache only needs context settings, not credentials inherited by the CLI.
	for key := range launch.env {
		if !contextLaunchEnv(key) {
			delete(launch.env, key)
		}
	}
	published = s.contextLaunches.CompareAndSwap(pane, placeholder, contextLaunch{
		gen: gen, pid: p.pid, kind: kind, session: session, at: time.Now(), launch: launch,
	})
	return launch
}

func (s *Server) claimPaneLaunchGen(pane string, placeholder contextLaunch) {
	for {
		cur, loaded := s.contextLaunches.Load(pane)
		if !loaded {
			if _, existed := s.contextLaunches.LoadOrStore(pane, placeholder); !existed {
				return
			}
			continue
		}
		if cur.(contextLaunch).gen >= placeholder.gen {
			return
		}
		if s.contextLaunches.CompareAndSwap(pane, cur, placeholder) {
			return
		}
	}
}

func (s *Server) launchConfigRoot(kind string, env map[string]string) string {
	switch kind {
	case "claude":
		if env == nil {
			return claudeRoot(s.home)
		}
		return cmp.Or(env["CLAUDE_CONFIG_DIR"], filepath.Join(cmp.Or(env["HOME"], s.home), ".claude"))
	case "codex":
		if env == nil {
			return codexRoot(s.home)
		}
		return cmp.Or(env["CODEX_HOME"], filepath.Join(cmp.Or(env["HOME"], s.home), ".codex"))
	}
	return ""
}

func outerForeground(matches []proc, processes map[int]*proc) *proc {
	candidates := make(map[int]bool, len(matches))
	for _, p := range matches {
		candidates[p.pid] = true
	}
	var outer *proc
	for i := range matches {
		p := &matches[i]
		q := processes[p.pid]
		for q != nil && q.ppid > 0 && !candidates[q.ppid] {
			q = processes[q.ppid]
		}
		if q != nil && candidates[q.ppid] {
			continue
		}
		if outer != nil {
			return nil // multiple unrelated foreground agents
		}
		outer = p
	}
	return outer
}

func contextLaunchEnv(key string) bool {
	switch key {
	case "HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_MODEL", "ANTHROPIC_BETAS",
		"CLAUDE_CODE_DISABLE_1M_CONTEXT", "CLAUDE_CODE_MAX_CONTEXT_TOKENS", "DISABLE_COMPACT",
		"DISABLE_AUTO_COMPACT", "CLAUDE_CODE_AUTO_COMPACT_WINDOW", "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE":
		return true
	}
	return strings.HasPrefix(key, "ANTHROPIC_DEFAULT_") && strings.HasSuffix(key, "_MODEL")
}
