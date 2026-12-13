package collie

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAgyTermsScreen(t *testing.T) {
	screen := readDialogFixture(t, "agy-terms")
	gcp := agyTermsTitle + "\n\nTerms of Service: https://cloud.google.com/terms\n\n"
	for _, tc := range []struct {
		name, screen string
	}{
		{"capture", screen},
		{"narrow capture", readDialogFixture(t, "agy-terms-narrow")},
		{"previous focused", strings.Replace(screen, "[Previous]      [Done]", ">  Previous       [Done]", 1)},
		{"done focused", strings.Replace(screen, "[Previous]      [Done]", "[Previous]      >  Done", 1)},
		{"GCP without checkbox", gcp + "    [Previous]   > [Done]\n\n  ←/→ Navigate · enter Select\n"},
		{"wrapped controls and hints", gcp + " \t> [Previous]\n     [Done]\n\n  ↑/↓ Navigate · ←/→\n  Navigate · space Toggle ·\n  enter Confirm\n       auto · Gemini 4 Neon · high\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, visible := visibleApproval(tc.screen)
			if !visible || !a.TerminalOnly || len(a.Choices) != 0 {
				t.Fatalf("expected a terminal-only approval, got visible=%v approval=%+v", visible, a)
			}
			mark := classifyApproval(a)
			if mark == nil || mark.Label != "条款确认 · 数据使用" || !strings.HasPrefix(a.Question, "Antigravity · "+agyTermsTitle+"\n") ||
				!strings.Contains(a.Question, "[Done]") {
				t.Fatalf("missing terms heading, instructions or mark: %+v, mark=%+v", a, mark)
			}
			if _, ok := (dialogSelection{Choice: "esc"}).pick(a); ok {
				t.Fatal("terminal-only approval accepted a shortcut")
			}
			ansi := strings.Replace(tc.screen, "Previous", "\x1b[7mPrevious\x1b[0m", 1)
			if empty, found := workerInputState(ansi, "agy"); empty || found {
				t.Fatalf("terms page contains no composer: empty=%v, found=%v", empty, found)
			}
		})
	}
	for _, draft := range []string{"", "unsent user input"} {
		quoted := "● The terminal displayed:\n" + screen + "\n────\n> " + draft + "\n────\n? for shortcuts      auto · Gemini 4 Neon · high\n"
		if screenAsks(quoted) || workerHasDraft(quoted, "agy", "idle") != (draft != "") {
			t.Fatalf("quoted terms interfered with composer %q", draft)
		}
	}
}

func TestAgyTermsBlocksStartup(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	now := time.Now()
	sp.s.herdr.nowFn = func() time.Time { return now }
	w := &Worker{Name: "terms", Kind: "agy", Thread: mainThread, Status: "idle", WorkspaceID: "w1"}
	w.PaneID = f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
	p := f.panes[w.PaneID]
	p.screen = readDialogFixture(t, "agy-terms")
	sp.st.Workers[w.Name] = w
	// Keep the Router idle at a fixture pane so it can receive the BLOCKED
	// event without starting a real process.
	router := f.add("w2", routerName, routerName, "claude", sp.s.home)
	f.panes[router].sim = true
	first := sp.ingestLocked("system", mainThread, routerName, "first worker task", "", w.Name, w.Name)

	for range 2 {
		sp.tick(t.Context())
	}
	if w.Status != "blocked" || !w.TurnAt.IsZero() || first.Status != "queued" || !first.FirstDeliveryAttemptAt.IsZero() {
		t.Fatalf("want blocked before the first attempt: status=%q, turn=%v, trigger=%+v", w.Status, w.TurnAt, first)
	}
	entry := sp.lastAskLocked(w.PaneID)
	if entry == nil || len(entry.Ask.Choices) != 0 {
		t.Fatalf("expected a decision requiring terminal interaction, got %+v", entry)
	}
	var reports int
	for _, event := range sp.st.Triggers {
		if event.Source != "worker" || event.Ref != w.Name {
			continue
		}
		reports++
		for _, want := range []string{"BLOCKED", agyTermsTitle, w.PaneID, entry.ID, "[Done]", "collie stop " + w.Name} {
			if !strings.Contains(event.Text, want) {
				t.Fatalf("blocked event misses %q: %s", want, event.Text)
			}
		}
	}
	if reports != 1 {
		t.Fatalf("got %d blocked events, want one", reports)
	}
	var he *HerdrError
	if err := sp.s.herdr.Prompt(t.Context(), w.PaneID, first.Text); !errors.As(err, &he) || he.Code != "agent_blocked" {
		t.Fatalf("prompt at terms page = %v, want agent_blocked", err)
	}
	if len(p.said) != 0 || len(p.writes) != 0 || len(p.sentKeys) != 0 {
		t.Fatal("Collie sent input to the terms page")
	}

	// The user selected Done. The same queued trigger must be sent once.
	p.sim, p.detection = true, "────\n>\n────"
	now = now.Add(blockedCheckTTL + time.Millisecond)
	sp.tick(t.Context())
	now = now.Add(blockedCheckTTL + time.Millisecond)
	sp.tick(t.Context())
	if first.Status != "delivered" || len(p.said) != 1 || !strings.Contains(p.said[0], first.Text) {
		t.Fatalf("expected the original task to be delivered once after confirmation: status=%q, sent=%q", first.Status, p.said)
	}
	if entry.Ask.Done == nil {
		t.Fatal("terms decision is still open after the composer returned")
	}
}

func TestStopAgyWorkerAtTerms(t *testing.T) {
	screen := readDialogFixture(t, "agy-terms")
	for _, tc := range []struct {
		name, screen, owner string
		wantErr             bool
	}{
		{"terms", screen, "terms", false},
		{"real draft", screen + "\n> unsent user input\n", "terms", true},
		{"different owner", screen, "other", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			w := &Worker{Name: "terms", Kind: "agy", Thread: mainThread, Status: "idle", WorkspaceID: "w1"}
			w.PaneID = f.add(w.WorkspaceID, w.Name, tc.owner, w.Kind, sp.s.home)
			f.panes[w.PaneID].screen = tc.screen
			sp.st.Workers[w.Name] = w

			err := sp.s.stopWorker(t.Context(), w.Name)
			if tc.wantErr {
				var he *HerdrError
				if !errors.As(err, &he) || he.Code != "worker_pane_in_use" || w.Stopped || f.count("pane.close") != 0 {
					t.Fatalf("stop should preserve the pane: err=%v, worker=%+v", err, w)
				}
			} else if err != nil || !w.Stopped || f.count("pane.close") != 1 || f.count("pane.send_keys") != 0 {
				t.Fatalf("stop should close the startup pane without sending keys: err=%v, worker=%+v", err, w)
			}
		})
	}
}
