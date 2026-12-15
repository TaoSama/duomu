package duomu

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// herdr's agent.start types the agent's own command (claude, codex, agy) at
// the pane's shell prompt, so an alias with another name never runs. To start
// through one, Collie types the alias itself, waits for herdr to see the agent
// it launches, then gives it its name as agent.start would.

const (
	shellPromptWait = 10 * time.Second
	aliasStartWait  = 60 * time.Second
	aliasPoll       = 500 * time.Millisecond
	promptLines     = 5
	zshUpdatePrompt = "[oh-my-zsh] Would you like to update? [Y/n]"
)

// waitPrompt waits, for shellPromptWait at most, until the pane's shell
// shows its prompt: some output that has stopped changing. It returns that
// output so launch can distinguish new diagnostics from shell startup text. Typed while rc
// files still run ("Last login…", plugin managers), a line can be read or
// flushed by them.
func (s *Server) waitPrompt(ctx context.Context, paneID string) (string, error) {
	last := ""
	declined := false
	for until := time.Now().Add(shellPromptWait); time.Now().Before(until); {
		if rr, err := s.herdr.Read(ctx, paneID, "recent", "text", promptLines); err == nil {
			text := strings.TrimSpace(rr.Text)
			if strings.HasSuffix(text, zshUpdatePrompt) {
				if !declined {
					if err := s.herdr.SendKeys(ctx, paneID, "n"); err != nil {
						return "", err
					}
					declined = true
				}
			} else if text != "" && text == last {
				return text, nil
			}
			last = text
		}
		if err := sleepCtx(ctx, aliasPoll); err != nil {
			return "", err
		}
	}
	if strings.HasSuffix(last, zshUpdatePrompt) {
		return "", launchError("configuration", fmt.Errorf("shell startup is still waiting at %s", zshUpdatePrompt))
	}
	return last, nil // a slow rc file: the terminal keeps what we type until the shell reads it
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// startThroughAlias runs a's command line plus args in paneID's shell. Like
// agent.start, an "agent_not_ready" error means the agent is up but sitting
// on a dialog.
func (s *Server) startThroughAlias(ctx context.Context, paneID, name, herdrKind string, a *LauncherAlias, args []string) error {
	if !aliasNameRe.MatchString(a.Name) {
		return fmt.Errorf("bad alias name %q", a.Name)
	}
	before, err := s.waitPrompt(ctx, paneID)
	if err != nil {
		return err
	}
	line, err := shellLine(append([]string{a.Name}, aliasArgs(a, args)...))
	if err == nil && a.Via != "" {
		line, err = shellLine([]string{a.Via, "-ic", line})
	}
	if err != nil {
		return err
	}
	if err := s.herdr.Type(ctx, paneID, line); err != nil {
		return err
	}
	return s.awaitAgent(ctx, paneID, name, herdrKind, before)
}

// awaitAgent waits until the pane's agent of herdrKind is up, renaming it to
// name. An "agent_not_ready" error means the agent is up but sitting on a
// dialog. before holds the pane's pre-launch output, so a missing-command
// diagnostic printed after typing is classified as a launch failure.
func (s *Server) awaitAgent(ctx context.Context, paneID, name, herdrKind, before string) error {
	named := false
	for until := time.Now().Add(aliasStartWait); ; {
		p, err := s.herdr.Pane(ctx, paneID)
		if err == nil && deref(p.Agent) == herdrKind {
			if !named {
				if err := s.herdr.Call(ctx, "agent.rename", map[string]any{"target": paneID, "name": name}, nil); err != nil {
					return fmt.Errorf("agent 起来了，但没能命名为 %s：%w", name, err)
				}
				named = true
			}
			switch p.AgentStatus {
			case "idle", "done":
				return nil
			case "blocked":
				return &HerdrError{Code: "agent_not_ready", Message: "agent is waiting on a dialog"}
			}
		}
		if err == nil && !named && p.Agent == nil {
			if rr, err := s.herdr.Read(ctx, paneID, "recent", "text", promptLines); err == nil {
				for raw := range strings.SplitSeq(rr.Text, "\n") {
					diagnostic := strings.TrimSpace(raw)
					if missingLaunchLine.MatchString(diagnostic) && !strings.Contains(before, diagnostic) {
						return classifyLaunch(fmt.Errorf("alias %s 没有启动 %s", name, herdrKind), paneID, strings.TrimSpace(rr.Text))
					}
				}
			}
		}
		if time.Now().After(until) {
			if named {
				return &HerdrError{Code: "agent_not_ready", Message: "agent did not become ready"}
			}
			return fmt.Errorf("alias %s 没有启动 %s（到终端里看看它停在哪）", name, herdrKind)
		}
		if err := sleepCtx(ctx, aliasPoll); err != nil {
			return err
		}
	}
}
