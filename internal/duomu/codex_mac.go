package duomu

import (
	"context"
	"log"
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
func (s *Server) codexLaunchArgs(herdrKind, paneID string, alias *LauncherAlias, args []string, env map[string]string) []string {
	args = codexPaneEnvArgs(herdrKind, paneID, args, env)
	if herdrKind != "codex" || !s.paneOnMac(paneID) || slices.Contains(args, codexNoDaemonFlag) ||
		alias != nil && slices.Contains(alias.launchArgs(), codexNoDaemonFlag) {
		return args
	}
	return insertBeforeDoubleDash(args, []string{codexNoDaemonFlag})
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

// tellCodexResumes has herdr reopen Codex sessions on Macs with the flag after
// it restarts; its own `codex resume` would go back to the background server.
// herdr keeps the command when the pane's session changes, so tell it again.
func (sp *Super) tellCodexResumes(ctx context.Context, told codexResumes, agents []Agent) codexResumes {
	next := codexResumes{}
	for _, a := range agents {
		if deref(a.Agent) != "codex" || a.Session == nil || a.Session.Kind != "id" || !sp.s.paneOnMac(a.PaneID) {
			continue
		}
		was, id := told[a.PaneID], a.Session.Value
		if was.session == id && !was.failed {
			next[a.PaneID] = was
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, codexResumeTimeout)
		err := sp.s.herdr.Call(callCtx, "pane.report_agent_session", map[string]any{
			"pane_id": a.PaneID, "source": "duomu", "agent": "codex",
			"resume_argv": []string{"codex", codexNoDaemonFlag, "resume", id},
		}, nil)
		cancel()
		if err != nil && was.session != id { // tried again on the next tick, logged once
			log.Printf("codex in %s: herdr would resume it in the background server: %v", a.PaneID, err)
		}
		next[a.PaneID] = codexResume{session: id, failed: err != nil}
	}
	return next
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
