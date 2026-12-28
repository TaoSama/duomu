package duomu

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOfflineMachinePastAwayGraceDoesNotKillWorkers(t *testing.T) {
	localHerdr := newFakeHerdr(t)
	remoteHerdr := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localHerdr)
	var clockMu sync.Mutex
	curNow := time.Now()
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		curNow = curNow.Add(d)
		return curNow
	}
	sp.nowFn = getNow

	const machine = "remote-node"
	addOnlineRemoteMachine(sp.s.herdr, machine, t.TempDir(), remoteHerdr.dial)
	sp.s.herdr.mu.RLock()
	node := sp.s.herdr.remote[machine]
	sp.s.herdr.mu.RUnlock()

	// Keep the local hub answering with a router pane so len(answered) > 0
	// throughout the remote outage.
	localHerdr.add("w-router", routerLabel, routerName, "claude", sp.routerDir())

	bgPaneLocal := remoteHerdr.add("w-bg", "worker-bg", "worker-bg", "codex", "/repo")
	remoteHerdr.panes[bgPaneLocal].status = "idle"
	idlePaneLocal := remoteHerdr.add("w-idle", "worker-idle", "worker-idle", "codex", "/repo")
	remoteHerdr.panes[idlePaneLocal].status = "idle"
	vanishPaneLocal := remoteHerdr.add("w-vanish", "worker-vanish", "worker-vanish", "codex", "/repo")
	remoteHerdr.panes[vanishPaneLocal].status = "idle"

	now := getNow()
	bgWait := &workerBackgroundWait{Hash: "bg-hash", Since: now}
	wBG := &Worker{
		Name: "worker-bg", Kind: "codex", Machine: machine, Thread: mainThread,
		Status: "idle", PaneID: join(bgPaneLocal, machine), WorkspaceID: join("w-bg", machine),
		CreatedAt: now.Add(-time.Hour), Background: bgWait, DraftTrigger: "t-draft-1",
	}
	wIdle := &Worker{
		Name: "worker-idle", Kind: "codex", Machine: machine, Thread: mainThread,
		Status: "idle", PaneID: join(idlePaneLocal, machine), WorkspaceID: join("w-idle", machine),
		CreatedAt: now.Add(-time.Hour),
	}
	wVanish := &Worker{
		Name: "worker-vanish", Kind: "codex", Machine: machine, Thread: mainThread,
		Status: "idle", PaneID: join(vanishPaneLocal, machine), WorkspaceID: join("w-vanish", machine),
		CreatedAt: now.Add(-time.Hour),
	}
	sp.mu.Lock()
	sp.st.Workers[wBG.Name] = wBG
	sp.st.Workers[wIdle.Name] = wIdle
	sp.st.Workers[wVanish.Name] = wVanish
	sp.mu.Unlock()

	// Observe all remote workers alive first.
	sp.tick(t.Context())
	sp.mu.Lock()
	seenAll := sp.workerSeenLive[wBG.Name] && sp.workerSeenLive[wIdle.Name] && sp.workerSeenLive[wVanish.Name]
	sp.mu.Unlock()
	if !seenAll {
		t.Fatal("precondition: remote workers were not observed live before disconnect")
	}

	// Disconnect the remote node while the local hub keeps answering.
	sp.s.herdr.detach(machine, node)
	advance(5 * time.Second)
	sp.tick(t.Context())

	// Advance well past awayGrace so away[machine] becomes false.
	pastAway := advance(awayGrace + time.Minute)
	if away := sp.awayMachines(map[string]bool{"": true}, pastAway); away[machine] {
		t.Fatalf("precondition: expected away[%q] to expire after awayGrace", machine)
	}
	sp.mu.Lock()
	unansweredAt := sp.unanswered[machine]
	sp.mu.Unlock()
	if unansweredAt.IsZero() {
		t.Fatal("expected sp.unanswered to retain offline timestamp past awayGrace")
	}

	// Run well past the 3-tick gone threshold while the remote node stays offline.
	for i := 0; i < workerMissThreshold+2; i++ {
		advance(2 * time.Second)
		sp.tick(t.Context())
	}

	sp.mu.Lock()
	for _, w := range []*Worker{wBG, wIdle, wVanish} {
		if w.Ended || w.Status == "gone" {
			t.Errorf("offline machine past awayGrace killed worker %s: %+v", w.Name, w)
		}
		if misses := sp.workerMissed[w.Name]; misses != 0 {
			t.Errorf("offline machine incremented workerMissed[%s] = %d, want 0", w.Name, misses)
		}
	}
	if wBG.Background == nil || wBG.Background.Hash != "bg-hash" {
		t.Errorf("offline outage cleared worker Background: %+v", wBG.Background)
	}
	if wBG.DraftTrigger != "t-draft-1" {
		t.Errorf("offline outage interrupted worker DraftTrigger = %q", wBG.DraftTrigger)
	}
	for _, tr := range sp.st.Triggers {
		if strings.Contains(tr.Text, "exited (its herdr pane is gone)") {
			t.Errorf("unexpected exit event while machine was offline: %s", tr.Text)
		}
	}
	sp.mu.Unlock()

	// Reconnect the remote node: wBG and wIdle are still alive, while wVanish's
	// pane genuinely disappeared.
	remoteHerdr.mu.Lock()
	delete(remoteHerdr.panes, vanishPaneLocal)
	remoteHerdr.mu.Unlock()
	node.Online = true
	sp.s.herdr.attach(node)

	for i := 0; i < workerMissThreshold+1; i++ {
		advance(2 * time.Second)
		sp.tick(t.Context())
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if wBG.Ended || wIdle.Ended {
		t.Fatalf("surviving workers ended after reconnect: bg=%+v idle=%+v", wBG, wIdle)
	}
	if !wVanish.Ended || wVanish.Status != "gone" {
		t.Fatalf("genuinely vanished worker was not marked gone after reconnect: %+v", wVanish)
	}
	for _, tr := range sp.st.Triggers {
		if strings.Contains(tr.Text, "is back: herdr restored its pane") {
			t.Errorf("unexpected revival spam after reconnect: %s", tr.Text)
		}
	}
}

func TestTickWorkersWithSamplesZeroSampleGuarded(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	base := time.Now()
	w := &Worker{
		Name: "remote-wk", Kind: "codex", Machine: "remote-node", Thread: mainThread,
		Status: "idle", PaneID: "w1:p1@remote-node", CreatedAt: base.Add(-time.Hour),
	}
	sp.st.Workers[w.Name] = w
	sp.workerSeenLive[w.Name] = true
	settled := map[string]*Worker{w.Name: w}

	t1 := base.Add(time.Second)
	realSample := tickAgentSample{sampledAt: t1}
	if !realSample.sameOrOlder(tickAgentSample{}) {
		t.Fatal("a zero sample must not advance past a real recorded sample")
	}
	if (tickAgentSample{}).sameOrOlder(tickAgentSample{}) {
		t.Fatal("two zero samples must stay non-blocking for legacy nil-sample tests")
	}

	// Other machine answered; target machine has no answer and expired awayGrace.
	answered := map[string]bool{"": true}
	away := map[string]bool{"remote-node": false}
	samples := map[string]tickAgentSample{"": {sampledAt: t1}}
	for i := 0; i < workerMissThreshold+2; i++ {
		sp.tickWorkersWithSamplesLocked(base.Add(time.Duration(i)*2*time.Second), false, settled, nil, answered, nil, away, samples)
	}
	if w.Ended || w.Status == "gone" || sp.workerMissed[w.Name] != 0 {
		t.Fatalf("unanswered machine killed worker via zero sample: worker=%+v misses=%d", w, sp.workerMissed[w.Name])
	}

	// Even if samples explicitly contains a zero-value entry, it must not count.
	for i := 0; i < workerMissThreshold+2; i++ {
		sp.tickWorkersWithSamplesLocked(base.Add(time.Duration(i+10)*2*time.Second), false, settled, nil,
			map[string]bool{"remote-node": true}, nil, nil, map[string]tickAgentSample{"remote-node": {}})
	}
	if w.Ended || w.Status == "gone" || sp.workerMissed[w.Name] != 0 {
		t.Fatalf("zero tickAgentSample advanced miss counter: worker=%+v misses=%d", w, sp.workerMissed[w.Name])
	}

	// Once real increasing live samples arrive from the target machine, 3 misses
	// still mark the worker gone as expected.
	for i := 1; i <= workerMissThreshold; i++ {
		ts := base.Add(time.Duration(i+20) * 2 * time.Second)
		sp.tickWorkersWithSamplesLocked(ts, false, settled, nil,
			map[string]bool{"remote-node": true}, nil, nil,
			map[string]tickAgentSample{"remote-node": {sampledAt: ts}})
	}
	if !w.Ended || w.Status != "gone" {
		t.Fatalf("confirmed live misses did not mark worker gone: %+v", w)
	}
}

func TestWorkerDraftDetectionForPlaceholdersAndSelectionStates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      string
		status    string
		screen    string
		wantDraft bool
	}{
		// Codex empty prompts and faded placeholders (new » glyph, wrapped, inverse cursor).
		{name: "codex new glyph dimmed placeholder", kind: "codex", status: "idle",
			screen: "• Done.\n» \x1b[2mAsk Codex to do anything\x1b[0m\n  GPT-6.2 · Context 4% used", wantDraft: false},
		{name: "codex new glyph truecolor gray placeholder", kind: "codex", status: "idle",
			screen: "• Done.\n» \x1b[38;2;153;153;153mAsk Codex to do anything\x1b[0m\n  ? for shortcuts", wantDraft: false},
		{name: "codex old glyph inverse cursor on dim placeholder", kind: "codex", status: "done",
			screen: "• Done.\n› \x1b[7mA\x1b[0m\x1b[2msk Codex to do anything\x1b[0m\n  ? for shortcuts", wantDraft: false},
		{name: "codex new glyph after markdown quote", kind: "codex", status: "idle",
			screen: "• Summary:\n> quoted markdown line\n\n» \x1b[2mAsk Codex to do anything\x1b[0m", wantDraft: false},
		{name: "codex new glyph wrapped faded placeholder", kind: "codex", status: "idle",
			screen: "» \x1b[2mAsk Codex to do\x1b[0m\n  \x1b[2manything\x1b[0m\n\n  ? for shortcuts", wantDraft: false},
		{name: "codex inverse cursor on dim placeholder", kind: "codex", status: "idle",
			screen: "» \x1b[7mA\x1b[0m\x1b[2msk Codex to do anything\x1b[0m", wantDraft: false},
		{name: "codex new glyph bare empty", kind: "codex", status: "idle",
			screen: "• Done.\n» ", wantDraft: false},
		{name: "codex built-in dimmed suggestion placeholder", kind: "codex", status: "idle",
			screen: "› \x1b[90mImprove documentation in @filename\x1b[0m", wantDraft: false},
		// Codex real drafts must remain protected (including placeholder-identical unstyled text and continuation lines).
		{name: "codex unstyled text matching placeholder is real draft", kind: "codex", status: "idle",
			screen: "› Ask Codex to do anything", wantDraft: true},
		{name: "codex new glyph unstyled text matching placeholder is real draft", kind: "codex", status: "idle",
			screen: "» Ask Codex to do anything", wantDraft: true},
		{name: "codex white text matching placeholder is real draft", kind: "codex", status: "idle",
			screen: "› \x1b[38;2;255;255;255mAsk Codex to do anything\x1b[0m", wantDraft: true},
		{name: "codex unstyled wrapped placeholder with continuation draft", kind: "codex", status: "idle",
			screen: "» Ask Codex to do\n  anything\n  extra continuation draft", wantDraft: true},
		{name: "codex faded wrapped placeholder with non-faded continuation draft", kind: "codex", status: "idle",
			screen: "» \x1b[2mAsk Codex to do\x1b[0m\n  \x1b[2manything\x1b[0m\n  extra continuation draft", wantDraft: true},
		{name: "codex bare empty prompt with continuation draft line", kind: "codex", status: "idle",
			screen: "» \n  continuation draft line", wantDraft: true},
		{name: "codex new glyph real draft", kind: "codex", status: "idle",
			screen: "» fix the failing test", wantDraft: true},
		{name: "codex placeholder with extra text is draft", kind: "codex", status: "idle",
			screen: "» Ask Codex to do anything about this bug", wantDraft: true},
		{name: "codex wrapped prefix with non-placeholder tail is draft", kind: "codex", status: "idle",
			screen: "» Ask Codex to do\n  my custom refactor", wantDraft: true},
		{name: "codex inverse cursor single char draft", kind: "codex", status: "idle",
			screen: "» \x1b[7mx\x1b[0m", wantDraft: true},
		{name: "codex inverse cursor plain tail draft", kind: "codex", status: "idle",
			screen: "» \x1b[7md\x1b[0mraft", wantDraft: true},
		{name: "codex truecolor white draft", kind: "codex", status: "idle",
			screen: "› \x1b[38;2;255;255;255mreal draft\x1b[0m", wantDraft: true},

		// Claude empty prompts (non-SGR escape, zero-width space, status bottom rule, unframed).
		{name: "claude empty prompt with non-SGR escape", kind: "claude", status: "idle",
			screen: "────\n❯\u00a0\x1b[K\n────", wantDraft: false},
		{name: "claude empty prompt with zero-width space", kind: "claude", status: "idle",
			screen: "────\n❯\u200b\n────", wantDraft: false},
		{name: "claude empty prompt below status-labeled bottom rule", kind: "claude", status: "done",
			screen: "────\n❯ [collie] old task\n● Finished.\n────\n❯\n─── 24% context ───\n  ⏵⏵ bypass permissions on", wantDraft: false},
		{name: "claude unframed bare empty prompt", kind: "claude", status: "done",
			screen: "● Finished.\n❯", wantDraft: false},
		{name: "claude historical prompt above output without active composer", kind: "claude", status: "working",
			screen: "❯ [collie] task\n● Working on it...", wantDraft: false},
		// Claude real drafts must remain protected.
		{name: "claude draft below status-labeled bottom rule", kind: "claude", status: "idle",
			screen: "────\n❯ [collie] old task\n● Finished.\n────\n❯ unsent reply\n─── 24% context ───\n  ⏵⏵ bypass permissions on", wantDraft: true},
		{name: "claude unframed real draft", kind: "claude", status: "idle",
			screen: "● Finished.\n❯ unsent draft", wantDraft: true},
		{name: "claude multiline draft with status bottom rule", kind: "claude", status: "idle",
			screen: "────\n❯\n  multiline draft\n─── 24% context ───", wantDraft: true},

		// Agy non-blocked selection states and faded placeholders.
		{name: "agy non-blocked bare current selection with header and sibling does not fall back to scrollback", kind: "agy", status: "done",
			screen: "> earlier user prompt\n● Replied.\n\nSelect model:\n> (current)\n  other option", wantDraft: false},
		{name: "agy non-blocked bare current selection with picker hint", kind: "agy", status: "idle",
			screen: "> earlier user prompt\n● Replied.\n\n> (current)\n  other option\n  ↑/↓ Navigate · enter Select", wantDraft: false},
		{name: "agy non-blocked model current selection with picker hint", kind: "agy", status: "idle",
			screen: "Select model:\n> Gemini 4 Neon (current)\n  Gemini 4 Carbon\n  ↑/↓ Navigate · enter Select", wantDraft: false},
		{name: "agy non-blocked model current selection with header and sibling", kind: "agy", status: "idle",
			screen: "Select model:\n> Gemini 4 Neon (current)\n  Gemini 4 Carbon", wantDraft: false},
		{name: "agy inverse cursor on dim placeholder", kind: "agy", status: "idle",
			screen: "│ > \x1b[7mT\x1b[0m\x1b[2mype your message...\x1b[0m │", wantDraft: false},
		// Agy real drafts must remain protected (including drafts starting or ending with (current)).
		{name: "agy bare current first line with indented continuation draft is protected", kind: "agy", status: "idle",
			screen: "> (current)\n  still typing details", wantDraft: true},
		{name: "agy bare current first line with indented continuation draft after scrollback is protected", kind: "agy", status: "done",
			screen: "> earlier user prompt\n● Replied.\n\n> (current)\n  still typing details", wantDraft: true},
		{name: "agy unframed real draft ending in current", kind: "agy", status: "idle",
			screen: "> check status (current)", wantDraft: true},
		{name: "agy unframed multiline real draft ending in current", kind: "agy", status: "idle",
			screen: "> check status (current)\n  second line of draft", wantDraft: true},
		{name: "agy boxed real draft ending in current", kind: "agy", status: "idle",
			screen: "│ > check status (current) │", wantDraft: true},
		{name: "agy ruled real draft ending in current without shortcut footer", kind: "agy", status: "idle",
			screen: "────\n> check status (current)\n────", wantDraft: true},
		{name: "agy real draft ending in current inside composer with footer", kind: "agy", status: "idle",
			screen: "────\n> check status (current)\n────\n? for shortcuts", wantDraft: true},
		{name: "agy lone uncontextualized current line is protected as draft", kind: "agy", status: "idle",
			screen: "> (current)", wantDraft: true},
		{name: "agy framed bare current draft is protected", kind: "agy", status: "idle",
			screen: "────\n> (current)\n────", wantDraft: true},
		{name: "agy real draft mentioning current", kind: "agy", status: "idle",
			screen: "> (current) config is broken", wantDraft: true},
		{name: "agy unstyled text matching placeholder is real draft", kind: "agy", status: "idle",
			screen: "> Ask anything", wantDraft: true},
		{name: "agy framed faded placeholder with extra draft line", kind: "agy", status: "idle",
			screen: "────\n> \x1b[2mType your message...\x1b[0m\n  my extra draft\n────", wantDraft: true},
		{name: "agy boxed real draft", kind: "agy", status: "idle",
			screen: "│ > unsent draft │", wantDraft: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := workerHasDraft(tc.screen, tc.kind, tc.status); got != tc.wantDraft {
				t.Fatalf("workerHasDraft(%s, %s) = %v, want %v (screen=%q)", tc.kind, tc.status, got, tc.wantDraft, tc.screen)
			}
		})
	}
}

func TestStopWorkerClosesIdlePlaceholdersAndProtectsRealDrafts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		kind     string
		status   string
		screen   string
		force    bool
		wantKeep bool
	}{
		{
			name:   "codex new glyph dimmed placeholder stops cleanly",
			kind:   "codex",
			status: "idle",
			screen: "• Done.\n» \x1b[2mAsk Codex to do anything\x1b[0m\n  ? for shortcuts",
		},
		{
			name:   "codex old glyph inverse cursor on dim placeholder stops cleanly",
			kind:   "codex",
			status: "done",
			screen: "• Done.\n› \x1b[7mA\x1b[0m\x1b[2msk Codex to do anything\x1b[0m\n  ? for shortcuts",
		},
		{
			name:   "codex wrapped faded placeholder stops cleanly",
			kind:   "codex",
			status: "idle",
			screen: "• Done.\n» \x1b[2mAsk Codex to do\x1b[0m\n  \x1b[2manything\x1b[0m\n\n  ? for shortcuts",
		},
		{
			name:   "claude empty prompt with status rule stops cleanly",
			kind:   "claude",
			status: "done",
			screen: "────\n❯ old prompt\n● Done.\n────\n❯\n─── 18% context ───",
		},
		{
			name:   "agy non-blocked current selection stops cleanly",
			kind:   "agy",
			status: "idle",
			screen: "> previous prompt\n● Done.\n\nSelect model:\n> (current)\n  other option",
		},
		{
			name:     "codex normal stop protects draft identical to placeholder text",
			kind:     "codex",
			status:   "idle",
			screen:   "› Ask Codex to do anything",
			force:    false,
			wantKeep: true,
		},
		{
			name:     "codex normal stop protects new glyph draft identical to placeholder text",
			kind:     "codex",
			status:   "idle",
			screen:   "» Ask Codex to do anything",
			force:    false,
			wantKeep: true,
		},
		{
			name:     "codex normal stop protects wrapped placeholder followed by continuation draft",
			kind:     "codex",
			status:   "idle",
			screen:   "» \x1b[2mAsk Codex to do\x1b[0m\n  \x1b[2manything\x1b[0m\n  unsent continuation line",
			force:    false,
			wantKeep: true,
		},
		{
			name:     "codex normal stop protects unstyled wrapped placeholder with continuation draft",
			kind:     "codex",
			status:   "idle",
			screen:   "» Ask Codex to do\n  anything\n  unsent continuation line",
			force:    false,
			wantKeep: true,
		},
		{
			name:     "agy normal stop protects bare (current) first line with indented continuation draft",
			kind:     "agy",
			status:   "idle",
			screen:   "> (current)\n  still typing details",
			force:    false,
			wantKeep: true,
		},
		{
			name:     "agy normal stop protects bare (current) multiline draft after scrollback",
			kind:     "agy",
			status:   "done",
			screen:   "> previous prompt\n● Done.\n\n> (current)\n  still typing details",
			force:    false,
			wantKeep: true,
		},
		{
			name:     "agy normal stop protects draft ending in (current)",
			kind:     "agy",
			status:   "idle",
			screen:   "> check status (current)",
			force:    false,
			wantKeep: true,
		},
		{
			name:     "agy normal stop protects multiline draft ending in (current)",
			kind:     "agy",
			status:   "idle",
			screen:   "> check status (current)\n  still typing details",
			force:    false,
			wantKeep: true,
		},
		{
			name:     "codex real draft still protected even with force",
			kind:     "codex",
			status:   "idle",
			screen:   "» do not discard this draft",
			force:    true,
			wantKeep: true,
		},
		{
			name:     "claude real draft still protected even with force",
			kind:     "claude",
			status:   "idle",
			screen:   "────\n❯ do not discard this draft\n────",
			force:    true,
			wantKeep: true,
		},
		{
			name:     "agy real draft still protected even with force",
			kind:     "agy",
			status:   "idle",
			screen:   "│ > do not discard this draft │",
			force:    true,
			wantKeep: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			w := &Worker{
				Name: "job", Kind: tc.kind, Thread: mainThread, Status: tc.status,
				WorkspaceID: "w-job", Session: "sess-1",
			}
			w.PaneID = f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
			p := f.panes[w.PaneID]
			p.status = tc.status
			p.screen = tc.screen
			sp.st.Workers[w.Name] = w

			err := sp.s.stopWorkerForce(t.Context(), w.Name, tc.force)
			if tc.wantKeep {
				var he *HerdrError
				if !errors.As(err, &he) || he.Code != "worker_pane_in_use" {
					t.Fatalf("stopWorkerForce err = %v, want worker_pane_in_use", err)
				}
				if w.Stopped || f.panes[w.PaneID] == nil || f.count("pane.close") != 0 || len(p.sentKeys) != 0 {
					t.Fatalf("real draft pane was not protected: worker=%+v closes=%d keys=%v", w, f.count("pane.close"), p.sentKeys)
				}
				return
			}
			if err != nil {
				t.Fatalf("stopWorkerForce unexpectedly failed: %v", err)
			}
			if !w.Stopped || !w.Ended || f.count("pane.close") != 1 {
				t.Fatalf("idle worker was not closed: worker=%+v closes=%d", w, f.count("pane.close"))
			}
		})
	}
}
