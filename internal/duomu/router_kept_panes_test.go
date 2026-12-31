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
	setFakePane(f, pane, func(p *fakePane) { p.session = "old-session" })
	if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
		t.Fatal(err)
	}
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
	if rt := sp.routerFallback; len(rt.KeptPanes) != 0 || len(rt.KeptSessions) != 0 || len(rt.PreservedWorkspaces) != 0 || len(sp.keptPaneRests) != 0 {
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
		"a turn":                func(p *fakePane) { p.status, p.screen = "working", "" },
		"a command":             func(p *fakePane) { p.screen = backgroundScreen },
		"a dialog":              func(p *fakePane) { p.status, p.screen = "blocked", permissionScreen },
		"a question":            func(p *fakePane) { p.status, p.screen = "blocked", claudeAsks("Which one?", "A", "B") },
		"text not sent, Claude": func(p *fakePane) { p.screen = "❯ half a thought" },
		"text not sent, Codex":  func(p *fakePane) { p.kind, p.screen = "codex", "› half a thought" },
		"text not sent, agy":    func(p *fakePane) { p.kind, p.screen = "agy", "> half a thought" },
		"an unknown state":      func(p *fakePane) { p.status = "unknown" },
		"somebody else's agent": func(p *fakePane) { p.name = "mine" },
		"an unknown page":       func(p *fakePane) { p.screen = "Welcome\n\nSomething new to read" },
		"a blank screen":        func(p *fakePane) { p.screen = "" },
		"a ! command, Claude": func(p *fakePane) {
			p.screen = "● Done.\n\n────\n! make deploy\n────\n  ! for bash mode"
		},
		"a ! command, Codex":     func(p *fakePane) { p.kind, p.screen = "codex", "› fix it\n\n• Done.\n\n! make deploy" },
		"a new session in it":    func(p *fakePane) { p.session = "new-session" },
		"an empty shell":         func(p *fakePane) { p.kind, p.name, p.screen, p.session = "", "", "$ ", "" },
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

// The IDs of a kept pane may come to name something else. It is not closed,
// and only its record goes, unless its session proves that it is the old one.
func TestRouterKeptPaneIDIsNotEnough(t *testing.T) {
	stranger := func(f *fakeHerdr, pane string) { f.panes[pane].session = "other" }
	for name, tc := range map[string]struct {
		change func(*Super, *fakeHerdr, string)
		record bool
	}{
		"another label": {func(_ *Super, f *fakeHerdr, pane string) {
			stranger(f, pane)
			f.ws[f.panes[pane].ws] = "my work"
		}, false},
		"another folder": {func(_ *Super, f *fakeHerdr, pane string) {
			stranger(f, pane)
			f.panes[pane].cwd = "/work/mine"
		}, false},
		"no label on record": {func(sp *Super, f *fakeHerdr, pane string) {
			stranger(f, pane)
			sp.routerFallback.PreservedWorkspaces = nil
		}, false},
		"the user's shell": {func(_ *Super, f *fakeHerdr, pane string) {
			f.ws[f.panes[pane].ws] = "my work"
			*f.panes[pane] = fakePane{ws: f.panes[pane].ws, cwd: "/work/mine", screen: "$ "}
		}, false},
		"renamed by the user":          {func(_ *Super, f *fakeHerdr, pane string) { f.ws[f.panes[pane].ws] = "my old session" }, true},
		"recorded without its session": {func(sp *Super, _ *fakeHerdr, _ string) { sp.routerFallback.KeptSessions = nil }, true},
	} {
		t.Run(name, func(t *testing.T) {
			sp, f, pane, look := newKeptPaneTest(t)
			setFakePane(f, pane, func(p *fakePane) { p.screen = "❯ " })
			sp.mu.Lock()
			f.mu.Lock()
			tc.change(sp, f, pane)
			f.mu.Unlock()
			sp.mu.Unlock()
			for range 3 {
				if !look(keptPaneIdle) {
					t.Fatal("closed a pane that may be the user's")
				}
			}
			if _, record := sp.routerFallback.KeptPanes[pane]; record != tc.record {
				t.Fatalf("still on record: %v, want %v", record, tc.record)
			}
		})
	}
}

// A standby closes nothing. After a takeover the record of the other hub's own
// pane neither closes nor hides the pane that has its ID here.
func TestRouterKeptPaneBelongsToItsHub(t *testing.T) {
	t.Run("standby", func(t *testing.T) {
		sp, f, pane, look := newKeptPaneTest(t)
		setFakePane(f, pane, func(p *fakePane) { p.screen = "❯ " })
		sp.s.ha = &haManager{role: "standby"}
		if !look(time.Minute) || !look(keptPaneIdle) {
			t.Fatal("a standby closed a pane")
		}
	})
	t.Run("demoted during the wait", func(t *testing.T) {
		sp, f, pane, look := newKeptPaneTest(t)
		setFakePane(f, pane, func(p *fakePane) { p.screen = "❯ " })
		look(time.Minute)
		sp.s.ha = &haManager{role: "fenced"}
		if !look(keptPaneIdle) {
			t.Fatal("a fenced hub closed a pane")
		}
	})
	t.Run("takeover", func(t *testing.T) {
		sp, f, pane, look := newKeptPaneTest(t)
		setFakePane(f, pane, func(p *fakePane) { p.screen = "❯ " })
		kept := sp.routerFallback.KeptSessions[pane]
		if kept.Hub == "" || !sp.routerRecoveryPaneExcludedLocked(pane, "") {
			t.Fatalf("not on record as this hub's: %+v", kept)
		}
		kept.Hub = "the other hub"
		sp.routerFallback.KeptSessions[pane] = kept
		if !look(time.Minute) || !look(keptPaneIdle) {
			t.Fatal("closed a pane that the other hub had kept")
		}
		if sp.routerRecoveryPaneExcludedLocked(pane, "") {
			t.Fatal("the other hub's record hides this hub's own pane")
		}
		f.mu.Lock()
		delete(f.panes, pane)
		f.mu.Unlock()
		look(time.Minute)
		if sp.routerFallback.KeptPanes[pane] == "" {
			t.Fatal("dropped the other hub's record, which it needs after a failback")
		}
	})
}

// Panes that nobody can read stay open for good. They must not use up the names
// of later main sessions.
func TestRouterKeptPanesLeaveNamesFree(t *testing.T) {
	sp, f, pane, now := newOutageRouterTest(t, "idle", "Something new to read")
	rt := &sp.routerFallback
	for i := range maxRouterNames + 3 {
		if !takeOver(t, sp, f, pane, nil) {
			t.Fatalf("switch %d closed the old pane", i)
		}
		pane = rt.Intent.NewPane
		setFakePane(f, pane, func(p *fakePane) { p.screen = "Something new to read" })
		*now = now.Add(time.Hour)
		if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
			t.Fatal(err)
		}
		rt.Phase, rt.Active, rt.CurrentSlotID, rt.Intent = fallbackExhausted, false, "", nil
	}
	if len(rt.KeptPanes) != maxRouterNames+3 {
		t.Fatalf("kept %d panes", len(rt.KeptPanes))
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
