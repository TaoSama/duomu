package duomu

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestAliasDeclinesShellUpdateBeforeTyping(t *testing.T) {
	f := newFakeHerdr(t)
	id := f.add("w", "work", "", "", "/example")
	p := f.panes[id]
	p.screen = "Last login\n[oh-my-zsh] Would you like to update? [Y/n] "
	p.onKeys = func(keys []string) {
		switch keys[0] {
		case "n":
			if len(p.writes) == 0 {
				p.screen += "\n% "
			}
		case "enter":
			if p.screen != "Last login\n[oh-my-zsh] Would you like to update? [Y/n] \n% " {
				return
			}
			p.kind = "codex"
		}
	}
	sp := newRouterTestSuper(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := sp.s.startThroughAlias(ctx, id, "worker", "codex", &LauncherAlias{Name: "example-cli"}, nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(p.sentKeys, []string{"n", "enter"}) || !slices.Equal(p.writes, []string{"example-cli"}) || p.name != "worker" {
		t.Fatalf("launch sent keys %q and text %q, agent name %q", p.sentKeys, p.writes, p.name)
	}
}

func TestAliasStopsOnNewMissingCommand(t *testing.T) {
	f := newFakeHerdr(t)
	id := f.add("w", "work", "", "", "/example")
	p := f.panes[id]
	p.screen = "未找到命令：old-command\n% "
	p.onKeys = func(keys []string) {
		if keys[0] == "enter" {
			p.screen += "example-cli\n未找到命令：example-cli\n% "
		}
	}
	sp := newRouterTestSuper(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := sp.s.startThroughAlias(ctx, id, "worker", "codex", &LauncherAlias{Name: "example-cli"}, nil)
	var failure *workerLaunchError
	if !errors.As(err, &failure) || failure.Category != "unavailable" {
		t.Fatalf("launch error = %v, want unavailable before timeout", err)
	}
}

func TestAliasReportsStuckShellUpdateAsConfiguration(t *testing.T) {
	f := newFakeHerdr(t)
	id := f.add("w", "work", "", "", "/example")
	p := f.panes[id]
	p.screen = zshUpdatePrompt
	sp := newRouterTestSuper(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), shellPromptWait+5*time.Second)
	defer cancel()

	err := sp.s.startThroughAlias(ctx, id, "worker", "codex", &LauncherAlias{Name: "example-cli"}, nil)
	if err == nil {
		t.Fatal("launch succeeded with the shell still waiting for input")
	}
	if failure := classifyLaunch(err, id, p.screen); failure.Category != "configuration" {
		t.Fatalf("launch error = %v, want configuration", failure)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(p.sentKeys, []string{"n"}) || len(p.writes) != 0 {
		t.Fatalf("launch sent keys %q and text %q, want only the update decline", p.sentKeys, p.writes)
	}
}
