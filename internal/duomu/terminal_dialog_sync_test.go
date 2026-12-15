package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type cliDialogFixture struct {
	name          string
	kind          string
	dialog        string
	dialog2       string
	workingScreen string
	idleScreen    string
	plainOutput   string
	subDialog     string
}

var threeCLIDialogFixtures = []cliDialogFixture{
	{
		name: "agy",
		kind: "agy",
		dialog: "Run command?\n" +
			"  go test ./...\n" +
			"> 1. Allow once\n" +
			"  2. Allow always\n" +
			"  3. Deny\n" +
			"↑/↓ Navigate · enter Confirm · esc Cancel\n" +
			"                                  auto · Gemini 4 Carbon · high",
		dialog2: "Allow file write?\n" +
			"  /tmp/out.txt\n" +
			"> 1. Allow once\n" +
			"  2. Deny\n" +
			"↑/↓ Navigate · enter Confirm · esc Cancel\n" +
			"                                  auto · Gemini 4 Carbon · high",
		workingScreen: "● Ran go test ./...\n" +
			"⠋ Running verification... (4s · esc to cancel)\n" +
			"────────────────────\n" +
			"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)\n" +
			"────────────────────\n" +
			"esc to cancel        auto · Gemini 4 Carbon · high",
		idleScreen: "● Done.\n" +
			"────────────────────\n" +
			"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)\n" +
			"────────────────────\n" +
			"? for shortcuts        auto · Gemini 4 Carbon · high",
		plainOutput: "=== RUN   TestSuite\n--- PASS: TestSuite (0.12s)\nPASS\n",
		subDialog:   "Provide feedback:\n> \nEnter to submit · Esc to cancel",
	},
	{
		name: "antigravity",
		kind: "antigravity",
		dialog: "Run command?\n" +
			"  git status\n" +
			"> 1. Allow once\n" +
			"  2. Deny\n" +
			"↑/↓ Navigate · enter Confirm · esc Cancel",
		dialog2: "Run second command?\n" +
			"  git diff\n" +
			"> 1. Allow once\n" +
			"  2. Deny\n" +
			"↑/↓ Navigate · enter Confirm · esc Cancel",
		workingScreen: "⣻ Analyzing output... (3s · esc to cancel)\n" +
			"────────────────────\n" +
			">\n" +
			"────────────────────\n" +
			"esc to cancel        auto · Gemini 4 Carbon · high",
		idleScreen: "● Completed.\n" +
			"────────────────────\n" +
			">\n" +
			"────────────────────\n" +
			"? for shortcuts        auto · Gemini 4 Carbon · high",
		plainOutput: "Compiling packages...\nDone building target\n",
		subDialog:   "Add note:\n> \nEnter to submit · Esc to cancel",
	},
	{
		name: "claude",
		kind: "claude",
		dialog: "────────────────────────────────────────\n" +
			" Bash command\n" +
			"   go test ./internal/collie/...\n" +
			" Do you want to proceed?\n" +
			" ❯ 1. Yes\n" +
			"   2. No\n" +
			" Esc to cancel · Tab to amend",
		dialog2: "────────────────────────────────────────\n" +
			" Edit file\n" +
			"   README.md\n" +
			" Do you want to proceed?\n" +
			" ❯ 1. Yes\n" +
			"   2. No\n" +
			" Esc to cancel · Tab to amend",
		workingScreen: "✶ Thinking… (5s · esc to interrupt)\n\n" +
			"────────────────────\n" +
			"❯ \n" +
			"────────────────────\n" +
			"  ⏵⏵ auto mode on · esc to interrupt",
		idleScreen: "● Finished.\n\n" +
			"────────────────────\n" +
			"❯ \n" +
			"────────────────────\n" +
			"  ? for shortcuts",
		plainOutput: "Running tests in internal/collie...\nok  github.com/TaoSama/collie/internal/collie\n",
		subDialog:   "────────────────────\n❯ Tell Claude what to do instead\n────────────────────\nEnter to submit · Esc to cancel",
	},
	{
		name: "codex",
		kind: "codex",
		dialog: "Would you like to run the following command?\n" +
			"  $ go test ./...\n" +
			"› 1. Yes, proceed\n" +
			"  2. No, and tell Codex what to do differently\n" +
			"  Press enter to confirm or esc to cancel",
		dialog2: "Would you like to run the following command?\n" +
			"  $ git status\n" +
			"› 1. Yes, proceed\n" +
			"  2. No, and tell Codex what to do differently\n" +
			"  Press enter to confirm or esc to cancel",
		workingScreen: "• Working (5s • esc to interrupt)\n\n" +
			"› Ask Codex to do anything\n\n" +
			"  ⏎ send   ⇧⏎ newline",
		idleScreen: "Done.\n\n" +
			"› Ask Codex to do anything\n\n" +
			"  GPT-6.2 Astra low fast · Context 4% used · 23.1K used · 258K window\n" +
			"  ← for agents · ? for shortcuts",
		plainOutput: "ok  github.com/TaoSama/collie/internal/collie 0.42s\n",
		subDialog:   "Tell Codex what to do instead:\n› \nEnter to submit · Esc to cancel",
	},
}

func testClock(start time.Time) (func() time.Time, func(time.Duration)) {
	var mu sync.Mutex
	cur := start
	return func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return cur
		}, func(d time.Duration) {
			mu.Lock()
			cur = cur.Add(d)
			mu.Unlock()
		}
}

func waitForBlockedRefresh(t *testing.T, h *Herdr, pane string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.RLock()
		probing := h.askProbing[pane]
		h.mu.RUnlock()
		if !probing {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for async blocked refresh on %s", pane)
}

func getAgentStatus(t *testing.T, h *Herdr, pane string) string {
	t.Helper()
	var got struct {
		Agent Agent `json:"agent"`
	}
	if err := h.Call(t.Context(), "agent.get", map[string]any{"target": pane}, &got); err != nil {
		t.Fatalf("agent.get: %v", err)
	}
	return got.Agent.AgentStatus
}

type sseEvent struct {
	name string
	data string
}

func readStreamChatUntil(t *testing.T, s *Server, pane string, match func(ev sseEvent) bool) []sseEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	mux := http.NewServeMux()
	mux.HandleFunc(paneChatRoute, s.streamChat)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/panes/"+pane+"/chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var events []sseEvent
	var curName string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			curName = strings.TrimPrefix(line, "event: ")
			continue
		}
		if strings.HasPrefix(line, "data: ") {
			ev := sseEvent{name: curName, data: strings.TrimPrefix(line, "data: ")}
			events = append(events, ev)
			if match(ev) {
				cancel()
				return events
			}
		}
	}
	t.Fatalf("SSE stream ended before condition matched; received %d events: %+v", len(events), events)
	return events
}

func TestTerminalDialogSyncDismissedClearsAcrossThreeCLIs(t *testing.T) {
	for _, tc := range threeCLIDialogFixtures {
		for _, target := range []struct {
			mode       string
			wantStatus string
			after      string
		}{
			{"working", "working", tc.workingScreen},
			{"idle", "idle", tc.idleScreen},
		} {
			t.Run(tc.name+"/"+target.mode, func(t *testing.T) {
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				sp.st.Settings.Paused = true
				nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC))
				sp.s.herdr.nowFn = nowFn

				pane := f.add("w1", "task", "worker-"+tc.name, tc.kind, "/tmp/proj")
				f.panes[pane].status = "blocked"
				f.panes[pane].screen = tc.dialog

				w := &Worker{
					Name:   "worker-" + tc.name,
					Kind:   tc.kind,
					Thread: mainThread,
					PaneID: pane,
					Status: "blocked",
				}
				sp.mu.Lock()
				sp.st.Workers[w.Name] = w
				sp.mu.Unlock()

				// Observe initial dialog via tick + agent.get.
				if got := getAgentStatus(t, sp.s.herdr, pane); got != "blocked" {
					t.Fatalf("initial status = %q, want blocked", got)
				}
				sp.tick(t.Context())
				entry := sp.lastAskLocked(pane)
				if entry == nil || entry.Ask == nil || entry.Ask.Done != nil {
					t.Fatalf("expected open DialogAsk after blocked tick, got %+v", entry)
				}
				if d := decisionOf(t, sp, "id="+entry.ID); d.Status != decisionOpen {
					t.Fatalf("initial decision status = %q, want open", d.Status)
				}

				// User dismisses dialog directly in terminal while herdr stays "blocked".
				f.mu.Lock()
				f.panes[pane].screen = target.after
				f.mu.Unlock()

				// Sample 1 after TTL: debounce holds "blocked" on the first screen change.
				advance(600 * time.Millisecond)
				if got := getAgentStatus(t, sp.s.herdr, pane); got != "blocked" {
					t.Fatalf("after 1st cleared sample: status = %q, want blocked (debounced)", got)
				}

				// Sample 2 after blockedClearHold: status clears to working/idle.
				advance(550 * time.Millisecond)
				if got := getAgentStatus(t, sp.s.herdr, pane); got != target.wantStatus {
					t.Fatalf("after 2nd cleared sample: status = %q, want %q", got, target.wantStatus)
				}

				// agent.list + Server.state + Super.tick + /api/super + /api/super/decision all sync.
				st := sp.s.state(t.Context())
				var stateStatus string
				for _, a := range st.Agents {
					if a.PaneID == pane {
						stateStatus = a.Status
					}
				}
				if stateStatus != target.wantStatus {
					t.Fatalf("Server.state agent status = %q, want %q", stateStatus, target.wantStatus)
				}

				sp.tick(t.Context())
				if entry.Ask.Done == nil {
					t.Fatalf("expected DialogAsk to be settled after terminal dismissal")
				}
				if d := decisionOf(t, sp, "id="+entry.ID); d.Status != decisionDone {
					t.Fatalf("decision by id status = %q, want done", d.Status)
				}
				if d := decisionOf(t, sp, "pane="+pane); d.Status != decisionDone {
					t.Fatalf("decision by pane status = %q, want done", d.Status)
				}

				rec := httptest.NewRecorder()
				sp.s.superSnapshot(rec, httptest.NewRequest(http.MethodGet, "/api/super", nil))
				var snap struct {
					Workers []Worker `json:"workers"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
					t.Fatalf("decode /api/super: %v", err)
				}
				var workerStatus string
				for _, sw := range snap.Workers {
					if sw.Name == w.Name {
						workerStatus = sw.Status
					}
				}
				if workerStatus != target.wantStatus {
					t.Fatalf("/api/super worker status = %q, want %q", workerStatus, target.wantStatus)
				}

				// streamChat SSE reports the cleared status with no approval card.
				readStreamChatUntil(t, sp.s, pane, func(ev sseEvent) bool {
					if ev.name != "live" {
						return false
					}
					var live map[string]any
					if json.Unmarshal([]byte(ev.data), &live) != nil {
						return false
					}
					if live["status"] != target.wantStatus {
						return false
					}
					if _, hasApproval := live["approval"]; hasApproval {
						t.Errorf("cleared streamChat live event still contains approval: %s", ev.data)
					}
					return true
				})
			})
		}
	}
}

func TestTerminalDialogSyncTransientRedrawDoesNotFalselyClear(t *testing.T) {
	for _, tc := range threeCLIDialogFixtures {
		if tc.kind == "antigravity" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.Paused = true
			nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 5, 0, 0, time.UTC))
			sp.s.herdr.nowFn = nowFn

			pane := f.add("w1", "task", "worker-"+tc.name, tc.kind, "/tmp/proj")
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = tc.dialog

			w := &Worker{Name: "worker-" + tc.name, Kind: tc.kind, Thread: mainThread, PaneID: pane, Status: "blocked"}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			sp.mu.Unlock()

			if got := getAgentStatus(t, sp.s.herdr, pane); got != "blocked" {
				t.Fatalf("initial status = %q, want blocked", got)
			}
			sp.tick(t.Context())
			entry := sp.lastAskLocked(pane)
			if entry == nil || entry.Ask.Done != nil {
				t.Fatalf("expected open ask, got %+v", entry)
			}

			// Transient 1-frame redraw flashes idle/working composer, then dialog returns.
			for _, flicker := range []string{tc.idleScreen, "", tc.workingScreen} {
				f.mu.Lock()
				f.panes[pane].screen = flicker
				f.mu.Unlock()

				advance(600 * time.Millisecond)
				if got := getAgentStatus(t, sp.s.herdr, pane); got != "blocked" {
					t.Fatalf("flicker %q falsely cleared status to %q", flicker, got)
				}
				sp.tick(t.Context())
				if entry.Ask.Done != nil {
					t.Fatalf("flicker %q falsely settled DialogAsk", flicker)
				}

				// Dialog repaints on the next frame; debounce counter resets.
				f.mu.Lock()
				f.panes[pane].screen = tc.dialog
				f.mu.Unlock()

				advance(600 * time.Millisecond)
				if got := getAgentStatus(t, sp.s.herdr, pane); got != "blocked" {
					t.Fatalf("after dialog repainted: status = %q, want blocked", got)
				}
			}

			if d := decisionOf(t, sp, "id="+entry.ID); d.Status != decisionOpen {
				t.Fatalf("decision status after transient redraws = %q, want open", d.Status)
			}
		})
	}
}

func TestTerminalDialogSyncVanishedDialogIntoPlainOutput(t *testing.T) {
	for _, tc := range threeCLIDialogFixtures {
		if tc.kind == "antigravity" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			h := newHerdr("", "test", t.TempDir())
			h.local.conn.dial = f.dial
			nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 10, 0, 0, time.UTC))
			h.nowFn = nowFn

			pane := f.add("w1", "task", "worker-"+tc.name, tc.kind, "/tmp/proj")
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = tc.dialog

			// First observe the parsed dialog (sets sawDialog = true).
			if got := getAgentStatus(t, h, pane); got != "blocked" {
				t.Fatalf("initial status = %q, want blocked", got)
			}

			// Dialog disappears into plain build output without composer.
			f.mu.Lock()
			f.panes[pane].screen = tc.plainOutput
			f.mu.Unlock()

			// Samples 1 and 2 hold "blocked".
			advance(600 * time.Millisecond)
			if got := getAgentStatus(t, h, pane); got != "blocked" {
				t.Fatalf("vanish sample 1: status = %q, want blocked", got)
			}
			advance(600 * time.Millisecond)
			if got := getAgentStatus(t, h, pane); got != "blocked" {
				t.Fatalf("vanish sample 2: status = %q, want blocked", got)
			}

			// Sample 3 after blockedVanishHold clears to "working".
			advance(1000 * time.Millisecond)
			if got := getAgentStatus(t, h, pane); got != "working" {
				t.Fatalf("vanish sample 3: status = %q, want working", got)
			}
		})
	}
}

func TestTerminalDialogSyncPreservesSpecialDialogs(t *testing.T) {
	t.Run("codex folded mid-turn question stays blocked", func(t *testing.T) {
		for _, fixture := range []string{"codex-question-queued", "codex-question-queued-linux"} {
			screen := readDialogFixture(t, fixture)
			if next, left := screenLeftDialog("codex", screen); left {
				t.Fatalf("%s falsely treated as left dialog (%q)", fixture, next)
			}
			f := newFakeHerdr(t)
			h := newHerdr("", "test", t.TempDir())
			h.local.conn.dial = f.dial
			nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 15, 0, 0, time.UTC))
			h.nowFn = nowFn

			pane := f.add("w1", "codex", "codex-1", "codex", "/tmp/proj")
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = screen

			for range 4 {
				if got := getAgentStatus(t, h, pane); got != "blocked" {
					t.Fatalf("%s status = %q, want blocked", fixture, got)
				}
				advance(700 * time.Millisecond)
			}
		}
	})

	t.Run("sub-dialogs with action hints stay blocked", func(t *testing.T) {
		for _, tc := range threeCLIDialogFixtures {
			if next, left := screenLeftDialog(tc.kind, tc.subDialog); left {
				t.Fatalf("%s sub-dialog falsely treated as left dialog (%q)", tc.name, next)
			}
			f := newFakeHerdr(t)
			h := newHerdr("", "test", t.TempDir())
			h.local.conn.dial = f.dial
			nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 16, 0, 0, time.UTC))
			h.nowFn = nowFn

			pane := f.add("w1", "task", "w-"+tc.name, tc.kind, "/tmp/proj")
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = tc.dialog
			if got := getAgentStatus(t, h, pane); got != "blocked" {
				t.Fatalf("initial = %q", got)
			}

			// Transition to sub-dialog (e.g., Tab to amend / text feedback).
			f.mu.Lock()
			f.panes[pane].screen = tc.subDialog
			f.mu.Unlock()
			for range 4 {
				advance(700 * time.Millisecond)
				if got := getAgentStatus(t, h, pane); got != "blocked" {
					t.Fatalf("%s sub-dialog cleared to %q, want blocked", tc.name, got)
				}
			}
		}
	})

	t.Run("unrecognized or empty screen without prior dialog stays blocked", func(t *testing.T) {
		for _, screen := range []string{"", "Waiting for custom confirmation..."} {
			f := newFakeHerdr(t)
			h := newHerdr("", "test", t.TempDir())
			h.local.conn.dial = f.dial
			nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 17, 0, 0, time.UTC))
			h.nowFn = nowFn

			pane := f.add("w1", "task", "w-agy", "agy", "/tmp/proj")
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = screen
			for range 4 {
				if got := getAgentStatus(t, h, pane); got != "blocked" {
					t.Fatalf("screen %q cleared to %q, want blocked", screen, got)
				}
				advance(700 * time.Millisecond)
			}
		}
	})
}

func TestTerminalDialogSyncSecondDialogSurfacesWhileHerdrStuckBlocked(t *testing.T) {
	for _, tc := range threeCLIDialogFixtures {
		if tc.kind == "antigravity" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.Paused = true
			nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 20, 0, 0, time.UTC))
			sp.s.herdr.nowFn = nowFn

			pane := f.add("w1", "task", "worker-"+tc.name, tc.kind, "/tmp/proj")
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = tc.dialog
			w := &Worker{Name: "worker-" + tc.name, Kind: tc.kind, Thread: mainThread, PaneID: pane, Status: "blocked"}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			sp.mu.Unlock()

			// Dialog 1 opens.
			getAgentStatus(t, sp.s.herdr, pane)
			sp.tick(t.Context())
			first := sp.lastAskLocked(pane)
			if first == nil || first.Ask.Done != nil {
				t.Fatalf("dialog 1 not open: %+v", first)
			}

			// Dialog 1 dismissed in terminal; herdr remains stuck on "blocked".
			f.mu.Lock()
			f.panes[pane].screen = tc.workingScreen
			f.mu.Unlock()
			advance(600 * time.Millisecond)
			getAgentStatus(t, sp.s.herdr, pane)
			advance(600 * time.Millisecond)
			if got := getAgentStatus(t, sp.s.herdr, pane); got != "working" {
				t.Fatalf("dialog 1 did not clear: %q", got)
			}
			sp.tick(t.Context())
			if first.Ask.Done == nil {
				t.Fatal("dialog 1 should be settled")
			}

			// Dialog 2 appears while herdr is still stuck on "blocked".
			f.mu.Lock()
			f.panes[pane].screen = tc.dialog2
			f.mu.Unlock()
			advance(600 * time.Millisecond)
			if got := getAgentStatus(t, sp.s.herdr, pane); got != "blocked" {
				t.Fatalf("dialog 2 status = %q, want blocked immediately", got)
			}
			sp.tick(t.Context())
			second := sp.lastAskLocked(pane)
			if second == nil || second.ID == first.ID || second.Ask.Done != nil {
				t.Fatalf("dialog 2 should open a new decision: first=%+v second=%+v", first, second)
			}
		})
	}
}

func TestTerminalDialogSyncDoesNotAffectRouterReplyOptions(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.Paused = true
	nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 25, 0, 0, time.UTC))
	sp.s.herdr.nowFn = nowFn

	tc := threeCLIDialogFixtures[0] // agy
	pane := f.add("w1", "task", "worker-agy", tc.kind, "/tmp/proj")
	f.panes[pane].status = "blocked"
	f.panes[pane].screen = tc.dialog
	w := &Worker{Name: "worker-agy", Kind: tc.kind, Thread: mainThread, PaneID: pane, Status: "blocked"}

	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	optEntry := sp.addEntryLocked("collie", mainThread, "Choose rollout strategy", "", "")
	optEntry.Options = []string{"Canary", "Full"}
	checkEntry := sp.addEntryLocked("collie", mainThread, "Please review the release notes", "", "")
	checkEntry.Check = true
	sp.mu.Unlock()

	// Open worker dialog.
	getAgentStatus(t, sp.s.herdr, pane)
	sp.tick(t.Context())
	askEntry := sp.lastAskLocked(pane)
	if askEntry == nil || askEntry.Ask.Done != nil {
		t.Fatalf("expected open worker ask, got %+v", askEntry)
	}

	// Dismiss worker dialog in terminal.
	f.mu.Lock()
	f.panes[pane].screen = tc.idleScreen
	f.mu.Unlock()
	advance(600 * time.Millisecond)
	getAgentStatus(t, sp.s.herdr, pane)
	advance(600 * time.Millisecond)
	if got := getAgentStatus(t, sp.s.herdr, pane); got != "idle" {
		t.Fatalf("worker status = %q, want idle", got)
	}
	sp.tick(t.Context())

	// Worker dialog settles, while Router --opt and --check remain open and pending.
	if d := decisionOf(t, sp, "id="+askEntry.ID); d.Status != decisionDone {
		t.Fatalf("worker dialog status = %q, want done", d.Status)
	}
	if d := decisionOf(t, sp, "id="+optEntry.ID); d.Status != decisionOpen || d.Kind != kindOptions {
		t.Fatalf("router --opt decision affected: %+v", d)
	}
	if d := decisionOf(t, sp, "id="+checkEntry.ID); d.Status != decisionOpen || d.Kind != kindCheck {
		t.Fatalf("router --check decision affected: %+v", d)
	}

	sp.mu.Lock()
	pending := sp.pendingLocked(time.Now())
	sp.mu.Unlock()
	var sawOpt, sawCheck bool
	for _, p := range pending {
		if p.ID == optEntry.ID {
			sawOpt = true
		}
		if p.ID == checkEntry.ID {
			sawCheck = true
		}
	}
	if !sawOpt || !sawCheck {
		t.Fatalf("expected both router pending decisions to remain intact, got %+v", pending)
	}
}

func TestTerminalDialogSyncWorkerDialogDirectSettle(t *testing.T) {
	for _, tc := range threeCLIDialogFixtures {
		if tc.kind == "antigravity" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.Paused = true

			pane := f.add("w1", "task", "worker-"+tc.name, tc.kind, "/tmp/proj")
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = tc.workingScreen

			w := &Worker{Name: "worker-" + tc.name, Kind: tc.kind, Thread: mainThread, PaneID: pane, Status: "blocked"}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			askEntry := sp.addAskLocked(w, &Approval{Question: "Allow?", Choices: []Choice{{Label: "Yes"}, {Label: "No"}}}, 0)
			sp.mu.Unlock()

			// First workerDialog observation debounces (does not surface or create another ask).
			sp.workerDialog(t.Context(), w)
			if askEntry.Ask.Done != nil {
				t.Fatal("first workerDialog observation should debounce")
			}

			// Second consecutive observation settles the open ask and updates worker status.
			sp.workerDialog(t.Context(), w)
			if askEntry.Ask.Done == nil {
				t.Fatal("second workerDialog observation should settle open ask")
			}
			sp.mu.Lock()
			gotStatus := w.Status
			entryCount := len(sp.st.Entries)
			sp.mu.Unlock()
			if gotStatus != "working" {
				t.Fatalf("worker status = %q, want working", gotStatus)
			}
			if entryCount != 1 {
				t.Fatalf("expected no zombie DialogAsk entries, got %d", entryCount)
			}
		})
	}
}

func TestTerminalDialogSyncConcurrentRace(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.Paused = true
	nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 30, 0, 0, time.UTC))
	sp.s.herdr.nowFn = nowFn

	var panes []string
	for _, tc := range threeCLIDialogFixtures {
		if tc.kind == "antigravity" {
			continue
		}
		p := f.add("w1", tc.name, "race-"+tc.name, tc.kind, "/tmp/proj")
		f.panes[p].status = "blocked"
		f.panes[p].screen = tc.dialog
		sp.mu.Lock()
		sp.st.Workers["race-"+tc.name] = &Worker{
			Name:   "race-" + tc.name,
			Kind:   tc.kind,
			Thread: mainThread,
			PaneID: p,
			Status: "blocked",
		}
		sp.mu.Unlock()
		panes = append(panes, p)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var wg sync.WaitGroup
	// Concurrent screen mutations and clock steps.
	wg.Go(func() {
		screens := []string{
			threeCLIDialogFixtures[0].dialog,
			threeCLIDialogFixtures[0].workingScreen,
			threeCLIDialogFixtures[0].idleScreen,
			threeCLIDialogFixtures[0].dialog2,
		}
		for i := range 24 {
			f.mu.Lock()
			for idx, p := range panes {
				tc := threeCLIDialogFixtures[idx]
				if idx == 1 {
					tc = threeCLIDialogFixtures[2]
				} else if idx == 2 {
					tc = threeCLIDialogFixtures[3]
				}
				switch i % 4 {
				case 0:
					f.panes[p].screen = tc.dialog
				case 1:
					f.panes[p].screen = tc.workingScreen
				case 2:
					f.panes[p].screen = tc.idleScreen
				case 3:
					f.panes[p].screen = tc.dialog2
				}
				_ = screens
			}
			f.mu.Unlock()
			advance(300 * time.Millisecond)
			time.Sleep(2 * time.Millisecond)
		}
		cancel()
	})

	// Concurrent agent.list + agent.get + Super.tick + Herdr.Read.
	for _, p := range panes {
		pane := p
		wg.Go(func() {
			for ctx.Err() == nil {
				var out struct {
					Agent Agent `json:"agent"`
				}
				_ = sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &out)
				_, _ = sp.s.herdr.Read(ctx, pane, "detection", "text", 0)
			}
		})
	}
	wg.Go(func() {
		for ctx.Err() == nil {
			sp.tick(ctx)
			_ = sp.s.state(ctx)
		}
	})
	wg.Wait()
	for _, p := range panes {
		waitForBlockedRefresh(t, sp.s.herdr, p)
	}
}

func TestTerminalDialogSyncAsyncListRefresh(t *testing.T) {
	for _, tc := range threeCLIDialogFixtures {
		if tc.kind == "antigravity" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.Paused = true
			nowFn, advance := testClock(time.Date(2026, 12, 8, 23, 40, 0, 0, time.UTC))
			sp.s.herdr.nowFn = nowFn

			pane := f.add("w1", "task", "async-"+tc.name, tc.kind, "/tmp/proj")
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = tc.dialog
			w := &Worker{Name: "async-" + tc.name, Kind: tc.kind, Thread: mainThread, PaneID: pane, Status: "blocked"}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			sp.mu.Unlock()

			// Observe dialog via agent.list (async blocked refresh) + Super.tick.
			_ = sp.s.state(t.Context())
			waitForBlockedRefresh(t, sp.s.herdr, pane)
			sp.tick(t.Context())
			entry := sp.lastAskLocked(pane)
			if entry == nil || entry.Ask.Done != nil {
				t.Fatalf("expected open ask after async list refresh, got %+v", entry)
			}

			// User dismisses dialog in terminal; herdr remains stuck on "blocked".
			f.mu.Lock()
			f.panes[pane].screen = tc.workingScreen
			f.mu.Unlock()

			wake, unsub := sp.s.herdr.listsUpdates()
			defer unsub()

			// Poll 1 after TTL: schedules async refresh, debounces to "blocked".
			advance(600 * time.Millisecond)
			_ = sp.s.state(t.Context())
			waitForBlockedRefresh(t, sp.s.herdr, pane)

			// Poll 2 after blockedClearHold: schedules async refresh, clears to "working" and wakes list subscribers.
			advance(600 * time.Millisecond)
			_ = sp.s.state(t.Context())
			waitForBlockedRefresh(t, sp.s.herdr, pane)

			select {
			case <-wake:
			case <-time.After(time.Second):
				t.Fatal("expected listWake notification when async blocked refresh cleared status")
			}

			st := sp.s.state(t.Context())
			var gotStatus string
			for _, a := range st.Agents {
				if a.PaneID == pane {
					gotStatus = a.Status
				}
			}
			if gotStatus != "working" {
				t.Fatalf("Server.state status after async refresh = %q, want working", gotStatus)
			}

			sp.tick(t.Context())
			if entry.Ask.Done == nil {
				t.Fatal("expected DialogAsk settled after async list refresh cleared status")
			}
		})
	}
}

