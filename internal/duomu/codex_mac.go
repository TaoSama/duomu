package duomu

import (
	"context"
	"errors"
	"log"
	"path"
	"slices"
	"strings"
	"time"
)

// On a Mac, Codex must run its commands itself: those run by its shared
// background server aren't below herdr, so macOS asks for folder access tool
// by tool. Codex has no setting for it and refuses the flag when given twice.
const codexNoDaemonFlag = "--no-daemon"

const codexResumeTimeout = 5 * time.Second

// codexLaunchArgs completes the args Duomu starts an agent with in paneID.
func (s *Server) codexLaunchArgs(ctx context.Context, herdrKind, paneID string, alias *LauncherAlias, args []string, env map[string]string) []string {
	args = codexPaneEnvArgs(herdrKind, paneID, args, env)
	if herdrKind != "codex" || !s.paneOnMac(paneID) {
		return args
	}
	_, machine := split(paneID)
	if alias == nil {
		alias = s.codexAlias(ctx, machine, "codex", "")
	}
	if !s.codexTakesFlag(ctx, machine, alias, args) {
		return args
	}
	return insertBeforeDoubleDash(args, []string{codexNoDaemonFlag})
}

// codexTakesFlag: typing a (nil: plain codex) then args surely accepts the
// flag. When unsure it doesn't: another prompt from macOS beats a failed launch.
func (s *Server) codexTakesFlag(ctx context.Context, machine string, a *LauncherAlias, args []string) bool {
	bound, ok := s.codexAliasArgs(ctx, machine, a)
	return ok && !slices.Contains(bound, "--") && !codexModeSet(append(bound, args...))
}

// codexModeSet: args already say where Codex runs. It refuses the flag twice
// and next to --remote; past "--" the same words are part of the prompt.
func codexModeSet(args []string) bool {
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[:i]
	}
	return slices.ContainsFunc(args, func(w string) bool {
		return w == codexNoDaemonFlag || w == "--remote" || strings.HasPrefix(w, "--remote=")
	})
}

func (s *Server) codexAlias(ctx context.Context, machine, name, via string) *LauncherAlias {
	a := s.findAliasOn(ctx, machine, name)
	if a == nil || a.Name != name || a.Kind != "codex" || a.Via != via {
		return nil
	}
	return a
}

// codexAliasArgs is what typing a's name puts after codex: the shell expands
// the command an alias runs again, unless it is the alias itself, so the inner
// alias's args come first. ok is false when its text or the list can't tell.
func (s *Server) codexAliasArgs(ctx context.Context, machine string, a *LauncherAlias) (args []string, ok bool) {
	for seen := map[string]bool{}; a != nil && !seen[a.Name]; {
		seen[a.Name] = true
		words, err := shellSplit(a.Command)
		segs, trailingOp := segmentsWithOps(words)
		if err != nil || len(segs) == 0 || trailingOp != "" {
			return nil, false
		}
		words = segs[len(segs)-1].words
		for len(words) > 0 && assignRe.MatchString(words[0].text) {
			words = words[1:]
		}
		if len(words) == 0 || slices.ContainsFunc(words, func(w shWord) bool { return w.expandShell || w.unquotedRedir }) {
			return nil, false
		}
		args = append(slices.Clone(a.launchArgs()), args...)
		if words[0].quotedLead {
			break
		}
		a = s.codexAlias(ctx, machine, words[0].text, a.Via)
	}
	snap, read := s.aliases.get(machine)
	return args, read && snap.err == ""
}

func (s *Server) paneOnMac(paneID string) bool {
	_, machine := split(paneID)
	m, err := s.herdr.machine(machine)
	return err == nil && strings.HasPrefix(m.OS, "darwin/") // offline: the launch itself reports it
}

// codexResumes is what herdr was told to run for each Codex pane.
type codexResumes map[string]codexResume

type codexResume struct {
	session string
	failed  bool
}

// tellCodexResumes has herdr reopen the Codex sessions Duomu started on Macs
// with the flag after it restarts; its own `codex resume` would go back to the
// background server. herdr keeps the command when the pane's session changes,
// so tell it again.
func (sp *Super) tellCodexResumes(ctx context.Context, told codexResumes, agents []Agent) codexResumes {
	next := codexResumes{}
	for _, a := range agents {
		if deref(a.Agent) != "codex" || a.Session == nil || a.Session.Kind != "id" ||
			a.Name == nil || sp.s.herdr.namedFor(a.PaneID) != *a.Name || !sp.s.paneOnMac(a.PaneID) {
			continue
		}
		was, id := told[a.PaneID], a.Session.Value
		if was.session == id && !was.failed {
			next[a.PaneID] = was
			continue
		}
		err := sp.s.tellCodexResume(ctx, a.PaneID, id)
		if err != nil && was.session != id { // tried again on the next tick, logged once
			log.Printf("codex in %s: herdr would resume it in the background server: %v", a.PaneID, err)
		}
		next[a.PaneID] = codexResume{session: id, failed: err != nil}
	}
	return next
}

func (s *Server) tellCodexResume(ctx context.Context, paneID, session string) error {
	ctx, cancel := context.WithTimeout(ctx, codexResumeTimeout)
	defer cancel()
	// The pane may run a Codex the user started since, under the old name.
	info, err := s.herdr.PaneProcessInfo(ctx, paneID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(info.ForegroundProcesses, func(p PaneProcess) bool { return codexRunsItself(p.Argv) }) {
		return errors.New("its foreground process is not a codex " + codexNoDaemonFlag)
	}
	// herdr types the command into the shell, which expands an alias codex.
	_, machine := split(paneID)
	if !s.codexTakesFlag(ctx, machine, s.codexAlias(ctx, machine, "codex", ""), nil) {
		return nil
	}
	return s.herdr.Call(ctx, "pane.report_agent_session", map[string]any{
		"pane_id": paneID, "source": "duomu", "agent": "codex",
		"resume_argv": []string{"codex", codexNoDaemonFlag, "resume", session},
	}, nil)
}

func codexRunsItself(argv []string) bool {
	if len(argv) == 0 || path.Base(argv[0]) != "codex" {
		return false
	}
	flag, end := slices.Index(argv, codexNoDaemonFlag), slices.Index(argv, "--")
	return flag > 0 && (end < 0 || flag < end)
}

func (sp *Super) startTellingCodexResumes(ctx context.Context, agents []Agent) {
	if !sp.codexResumesBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer sp.codexResumesBusy.Store(false)
		sp.codexResumes = sp.tellCodexResumes(ctx, sp.codexResumes, agents)
	}()
}
