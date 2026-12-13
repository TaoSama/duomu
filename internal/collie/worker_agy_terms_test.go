package collie

import (
	"errors"
	"strings"
	"testing"
)

func TestAgyTermsBlocksStartup(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.Paused = true
	w := &Worker{Name: "terms", Kind: "agy", Thread: mainThread, Status: "idle", WorkspaceID: "w1"}
	w.PaneID = f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
	f.panes[w.PaneID].screen = readDialogFixture(t, "agy-terms")
	sp.st.Workers[w.Name] = w

	for range 2 {
		sp.tick(t.Context())
	}
	if w.Status != "blocked" || !w.TurnAt.IsZero() {
		t.Fatalf("worker status = %q, turn = %v; want blocked before the first turn", w.Status, w.TurnAt)
	}
	entry := sp.lastAskLocked(w.PaneID)
	if entry == nil || len(entry.Ask.Choices) != 0 ||
		len(sp.st.Triggers) != 1 || !strings.Contains(sp.st.Triggers[0].Text, "BLOCKED") ||
		!strings.Contains(sp.st.Triggers[0].Text, "Terms of Service & Data Use") {
		t.Fatalf("expected one terms decision for the human, got entry=%+v, triggers=%+v", entry, sp.st.Triggers)
	}
	var he *HerdrError
	if err := sp.s.herdr.Prompt(t.Context(), w.PaneID, "first task"); !errors.As(err, &he) || he.Code != "agent_blocked" {
		t.Fatalf("prompt at terms page = %v, want agent_blocked", err)
	}
	if f.count("agent.prompt") != 0 || f.count("pane.send_keys") != 0 {
		t.Fatal("Collie sent input to the terms page")
	}
}

func TestStopAgyWorkerAtTerms(t *testing.T) {
	screen := readDialogFixture(t, "agy-terms")
	ansiScreen := strings.Replace(screen, "[x]", "\x1b[7m[x]\x1b[0m", 1)
	if empty, found := workerInputState(ansiScreen, "agy"); empty || found {
		t.Fatalf("terms page contains no composer: empty=%v, found=%v", empty, found)
	}
	for _, tc := range []struct {
		name, screen string
		wantErr      bool
	}{
		{"terms", screen, false},
		{"real draft", screen + "\n> unsent user input\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			w := &Worker{Name: "terms", Kind: "agy", Thread: mainThread, Status: "idle", WorkspaceID: "w1"}
			w.PaneID = f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
			f.panes[w.PaneID].screen = tc.screen
			sp.st.Workers[w.Name] = w

			err := sp.s.stopWorker(t.Context(), w.Name)
			if tc.wantErr {
				var he *HerdrError
				if !errors.As(err, &he) || he.Code != "worker_pane_in_use" || w.Stopped || f.count("pane.close") != 0 {
					t.Fatalf("stop should preserve a real draft: err=%v, worker=%+v", err, w)
				}
			} else if err != nil || !w.Stopped || f.count("pane.close") != 1 || f.count("pane.send_keys") != 0 {
				t.Fatalf("stop should close the startup pane without sending keys: err=%v, worker=%+v", err, w)
			}
		})
	}
}
