package duomu

import (
	"testing"
	"time"
)

// newKeptPaneTest has a main session that a switch replaced and left open while
// a command ran in its background. look moves the clock and looks once.
func newKeptPaneTest(t *testing.T) (sp *Super, f *fakeHerdr, pane string, look func(time.Duration) bool) {
	t.Helper()
	sp, f, pane, now := newOutageRouterTest(t, "idle", backgroundScreen)
	if !takeOver(t, sp, f, pane, nil) {
		t.Fatal("the old pane was closed")
	}
	return sp, f, pane, func(wait time.Duration) bool {
		t.Helper()
		*now = now.Add(wait)
		sp.closeFinishedKeptPanes(t.Context(), map[string]bool{"": true})
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.panes[pane] != nil
	}
}

func setFakePane(f *fakeHerdr, pane string, change func(*fakePane)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.panes[pane])
}

func TestRouterKeptPaneClosesOnceIdle(t *testing.T) {
	sp, f, pane, look := newKeptPaneTest(t)
	current := sp.routerFallback.Intent.NewPane
	setFakePane(f, pane, func(p *fakePane) { p.session = "old-session" })
	if !look(24 * time.Hour) {
		t.Fatal("closed a pane with a command in the background")
	}
	setFakePane(f, pane, func(p *fakePane) { p.screen = "❯ " })
	if !look(time.Minute) || !look(keptPaneIdle-time.Minute) {
		t.Fatal("closed the pane before it had been idle for long enough")
	}
	if look(time.Minute) {
		t.Fatal("the finished pane is still open")
	}
	look(time.Minute)
	if rt := sp.routerFallback; len(rt.KeptPanes) != 0 || len(rt.PreservedWorkspaces) != 0 || len(sp.keptPaneRests) != 0 {
		t.Fatalf("still remembers the closed pane: %v %v %v", rt.KeptPanes, rt.PreservedWorkspaces, sp.keptPaneRests)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.panes[current] == nil {
		t.Fatal("closed the current main session")
	}
	history.Lock()
	defer history.Unlock()
	for _, e := range history.list {
		if e.Session == "old-session" {
			return
		}
	}
	t.Fatal("the closed session is not in the history")
}

func TestRouterKeptPaneStaysWhileNeeded(t *testing.T) {
	for name, change := range map[string]func(*fakePane){
		"a turn":                 func(p *fakePane) { p.status, p.screen = "working", "" },
		"a command":              func(p *fakePane) { p.screen = backgroundScreen },
		"a dialog":               func(p *fakePane) { p.status, p.screen = "blocked", permissionScreen },
		"a question":             func(p *fakePane) { p.status, p.screen = "blocked", claudeAsks("Which one?", "A", "B") },
		"text not sent, Claude":  func(p *fakePane) { p.screen = "❯ half a thought" },
		"text not sent, Codex":   func(p *fakePane) { p.kind, p.screen = "codex", "› half a thought" },
		"text not sent, agy":     func(p *fakePane) { p.kind, p.screen = "agy", "> half a thought" },
		"an unknown state":       func(p *fakePane) { p.status = "unknown" },
		"somebody else's agent":  func(p *fakePane) { p.name = "mine" },
		"a program in its shell": func(p *fakePane) { p.kind, p.name, p.screen, p.shellPID, p.fgGroup = "", "", "$ ", 10, 11 },
		"text in its shell": func(p *fakePane) {
			p.kind, p.name, p.screen = "", "", "$ make deploy"
			p.shellPID, p.fgGroup, p.foregroundPID, p.foregroundName = 10, 10, 10, "zsh"
		},
	} {
		t.Run(name, func(t *testing.T) {
			sp, f, pane, look := newKeptPaneTest(t)
			setFakePane(f, pane, func(p *fakePane) { p.screen = "❯ "; change(p) })
			for range 3 {
				if !look(keptPaneIdle) {
					t.Fatal("closed a pane that is still needed")
				}
			}
			if sp.routerFallback.KeptPanes[pane] == "" {
				t.Fatal("forgot a pane that is still open")
			}
		})
	}
}

// The wait starts again after a turn that came and went between two looks.
func TestRouterKeptPaneWaitRestartsAfterATurn(t *testing.T) {
	_, f, pane, look := newKeptPaneTest(t)
	setFakePane(f, pane, func(p *fakePane) { p.screen = "❯ " })
	look(time.Minute)
	setFakePane(f, pane, func(p *fakePane) { p.seq += 2 })
	if !look(keptPaneIdle) || !look(keptPaneIdle-time.Minute) {
		t.Fatal("closed a pane that was used a moment ago")
	}
	if look(time.Minute) {
		t.Fatal("the finished pane is still open")
	}
}

func TestRouterKeptPaneClosesItsEmptyShell(t *testing.T) {
	_, f, pane, look := newKeptPaneTest(t)
	setFakePane(f, pane, func(p *fakePane) {
		p.kind, p.name, p.screen = "", "", "user@host:~$ "
		p.shellPID, p.fgGroup, p.foregroundPID, p.foregroundName = 10, 10, 10, "zsh"
	})
	if !look(time.Minute) || look(keptPaneIdle) {
		t.Fatal("want the shell closed after the wait, not before")
	}
}

func TestRouterTickClosesFinishedKeptPanes(t *testing.T) {
	sp, f, pane, look := newKeptPaneTest(t)
	setFakePane(f, pane, func(p *fakePane) { p.screen = "❯ " })
	look(time.Minute)
	clock := sp.now().Add(keptPaneIdle)
	sp.mu.Lock()
	sp.nowFn = func() time.Time { return clock }
	sp.mu.Unlock()
	sp.tick(t.Context())
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		open := f.panes[pane] != nil
		f.mu.Unlock()
		if !open {
			break
		}
		if time.Now().After(until) {
			t.Fatal("the tick left the finished pane open")
		}
	}
}
