package duomu

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestStopWorkerKeepsUserPanes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*Worker, *fakePane)
		keepJob bool
	}{
		{name: "focused sibling"},
		{name: "headless default focus", change: func(_ *Worker, p *fakePane) { p.focused, p.launchPending = true, true }},
		{name: "working worker pane", change: func(_ *Worker, p *fakePane) { p.status = "working" }, keepJob: true},
		{name: "background shell", change: func(_ *Worker, p *fakePane) {
			p.status = "done"
			p.screen = "────\n❯\n────\n⏵⏵ bypass permissions on · 1 shell"
		}, keepJob: true},
		{name: "unsent draft", change: func(_ *Worker, p *fakePane) {
			p.screen = "────\n❯ ask another question\n────"
		}, keepJob: true},
		{name: "shell after agent exit", change: func(_ *Worker, p *fakePane) { p.kind = "" }, keepJob: true},
		{name: "different session in the original pane", change: func(_ *Worker, p *fakePane) {
			p.log = "other-session.jsonl"
		}, keepJob: true},
		{name: "worker followed its name to a split", change: func(w *Worker, _ *fakePane) {
			w.PaneID = w.WorkspaceID + ":p2"
		}, keepJob: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			w := &Worker{Name: "job", Kind: "claude", Thread: mainThread, Status: "idle",
				WorkspaceID: "w-job", Session: "original-session"}
			jobPane := f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
			userPane := w.WorkspaceID + ":p2"
			f.panes[userPane] = &fakePane{ws: w.WorkspaceID, name: "human", kind: "claude", status: "working", focused: true}
			f.panes[jobPane].screen = workerIdleScreen(w.Kind)
			w.PaneID = jobPane
			sp.st.Workers[w.Name] = w
			if tc.change != nil {
				tc.change(w, f.panes[jobPane])
			}
			workspace := w.WorkspaceID

			if err := sp.s.stopWorker(t.Context(), w.Name); (err != nil) != tc.keepJob {
				t.Fatalf("stop result: %v", err)
			}
			if f.panes[userPane] == nil || f.ws[workspace] == "" || (f.panes[jobPane] != nil) != tc.keepJob {
				t.Fatalf("unexpected pane state after stop: %v, workspaces %v", f.panes, f.ws)
			}
			if f.count("workspace.close") != 0 || w.Session != "original-session" {
				t.Fatalf("stop closed a workspace or lost the conversation: %+v", w)
			}
			if tc.keepJob {
				if w.Stopped || w.Ended || w.PaneID == "" || w.WorkspaceID == "" || strings.Contains(chatEvents(sp), "已停止") {
					t.Fatalf("unconfirmed stop detached the worker: %+v", w)
				}
				if _, err := sp.resumeFrom(w.Name); err == nil {
					t.Fatal("a kept pane allowed a concurrent resume")
				}
				if tc.name != "working worker pane" && f.count("pane.send_keys") != 0 {
					t.Fatal("stop sent input to a protected pane")
				}
			} else if !w.Stopped || !w.Ended || w.PaneID != "" || w.WorkspaceID != "" {
				t.Fatalf("confirmed stop left scheduling active: %+v", w)
			}
		})
	}
}

func TestStopWorkerRestoresHerdrName(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{Name: "job", Kind: "agy", Status: "done", Thread: mainThread, WorkspaceID: "w-job"}
	w.PaneID = f.add(w.WorkspaceID, w.Name, "", "agy", sp.s.home)
	f.panes[w.PaneID].status = "done"
	f.panes[w.PaneID].emptyName = true
	f.panes[w.PaneID].screen = workerIdleScreen(w.Kind)
	sp.s.herdr.named[w.PaneID] = w.Name
	sp.st.Workers[w.Name] = w

	for _, kind := range []string{"agent", "pane"} {
		var reply struct {
			Type  string
			Agent Agent
			Pane  Agent
		}
		params := map[string]any{"pane_id": w.PaneID}
		if kind == "agent" {
			params = map[string]any{"target": w.PaneID}
		}
		if err := sp.s.herdr.Call(t.Context(), kind+".get", params, &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Type != kind+"_info" || (deref(reply.Agent.Name) != w.Name && deref(reply.Pane.Name) != w.Name) {
			t.Errorf("%s.get did not preserve the type and restore the name: %+v", kind, reply)
		}
	}
	if err := sp.s.stopWorker(t.Context(), w.Name); err != nil {
		t.Fatal(err)
	}
	if !w.Stopped || f.count("pane.close") != 1 {
		t.Fatalf("stop did not close the restored Agy worker: %+v", w)
	}
}

func TestStopWorkerGoneShell(t *testing.T) {
	for _, tc := range []struct {
		name       string
		change     func(*Worker, *fakePane, *fakeHerdr)
		wantRetain bool
	}{
		{name: "restored shell"},
		{name: "dirty repository", change: func(_ *Worker, p *fakePane, _ *fakeHerdr) { p.screen += " ✗" }},
		{name: "bash", change: func(_ *Worker, p *fakePane, _ *fakeHerdr) { p.screen = "user@host:~/collie$ " }},
		{name: "macOS zsh", change: func(_ *Worker, p *fakePane, _ *fakeHerdr) { p.screen = "user@host collie % " }},
		{name: "metadata revision", change: func(_ *Worker, p *fakePane, _ *fakeHerdr) { p.revision++ }},
		{name: "focused", wantRetain: true, change: func(_ *Worker, p *fakePane, _ *fakeHerdr) { p.focused = true }},
		{name: "scrollback", wantRetain: true, change: func(_ *Worker, p *fakePane, _ *fakeHerdr) { p.scrollback = 1 }},
		{name: "typed command", wantRetain: true, change: func(_ *Worker, p *fakePane, _ *fakeHerdr) { p.screen += " sleep 100" }},
		{name: "bash draft", wantRetain: true, change: func(_ *Worker, p *fakePane, _ *fakeHerdr) { p.screen = "user@host:~/collie$ echo '#'" }},
		{name: "foreground child", wantRetain: true, change: func(_ *Worker, p *fakePane, _ *fakeHerdr) { p.foregroundPID++ }},
		{name: "process info unavailable", wantRetain: true, change: func(_ *Worker, _ *fakePane, f *fakeHerdr) {
			f.processInfoError = &HerdrError{Code: "process_not_found"}
		}},
		{name: "active worker", wantRetain: true, change: func(w *Worker, _ *fakePane, _ *fakeHerdr) {
			w.Ended, w.Status = false, "idle"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			w := &Worker{Name: "job", Kind: "codex", Status: "gone", Ended: true, Thread: mainThread, WorkspaceID: "w-job"}
			w.PaneID = f.add(w.WorkspaceID, w.Name, "", "", "/tmp/collie")
			p := f.panes[w.PaneID]
			p.status, p.revision, p.screen = "unknown", 1, "➜  collie git:(main)"
			p.shellPID, p.foregroundPID = 100, 100
			if tc.change != nil {
				tc.change(w, p, f)
			}
			sp.st.Workers[w.Name] = w

			err := sp.s.stopWorker(t.Context(), w.Name)
			wantClose := !tc.wantRetain
			if (err == nil) != wantClose || w.Stopped != wantClose || (f.count("pane.close") == 1) != wantClose || len(p.sentKeys) != 0 {
				t.Fatalf("stop result = %v, stopped = %v, closes = %d, keys = %v", err, w.Stopped, f.count("pane.close"), p.sentKeys)
			}
		})
	}
}

func TestStopWorkerGoneShellInterruptsRemoteCodex(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"interrupted", http.StatusOK},
		{"interruption failed", http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			w := &Worker{Name: "job", Kind: "codex", Status: "gone", Ended: true,
				Thread: mainThread, WorkspaceID: "w-job@node", Session: "codex-session"}
			localPane := f.add("w-job", w.Name, "", "", "/tmp/collie")
			w.PaneID = join(localPane, "node")
			p := f.panes[localPane]
			p.status, p.revision, p.screen, p.shellPID = "unknown", 1, "➜  collie", 100
			sp.st.Workers[w.Name] = w

			interrupted := false
			sp.s.herdr.remote["node"] = &Machine{ID: "node", Online: true, conn: &herdrConn{dial: f.dial},
				client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					var body struct{ Thread string }
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						return nil, err
					}
					if req.Method != http.MethodPost || req.URL.Path != "/api/codex/interrupt" || body.Thread != w.Session || f.count("pane.close") != 0 {
						t.Errorf("unexpected interrupt request or order: %s %s %+v", req.Method, req.URL.Path, body)
					}
					interrupted = true
					return &http.Response{StatusCode: tc.status, Status: http.StatusText(tc.status), Body: io.NopCloser(strings.NewReader("{}"))}, nil
				})},
			}
			err := sp.s.stopWorker(t.Context(), w.Name)
			wantClose := tc.status == http.StatusOK
			if !interrupted || (err == nil) != wantClose || w.Stopped != wantClose || (f.count("pane.close") == 1) != wantClose ||
				(!wantClose && (w.PaneID != join(localPane, "node") || w.WorkspaceID != "w-job@node" || w.Session != "codex-session")) {
				t.Fatalf("interrupted = %v, stop result = %v, worker = %+v, closes = %d", interrupted, err, w, f.count("pane.close"))
			}
		})
	}
}

func TestStopWorkerInterruptsCodexWithoutPane(t *testing.T) {
	for _, tc := range []struct {
		name, pane, workspace, machine string
		shellDisappeared               bool
		status                         int
	}{
		{name: "no pane address", machine: "node", status: http.StatusOK},
		{name: "missing root pane", pane: "w-job:p1@node", workspace: "w-job@node", status: http.StatusOK},
		{name: "missing moved pane", pane: "w-job:p2@node", workspace: "w-job@node", status: http.StatusOK},
		{name: "shell disappeared", pane: "w-job:p1@node", workspace: "w-job@node", shellDisappeared: true, status: http.StatusOK},
		{name: "interrupt failed", machine: "node", status: http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			w := &Worker{Name: "job", Kind: "codex", Thread: mainThread, Session: "codex-session",
				PaneID: tc.pane, WorkspaceID: tc.workspace, Machine: tc.machine}
			sp.st.Workers[w.Name] = w
			if tc.shellDisappeared {
				f.add("w-job", w.Name, "", "", sp.s.home)
				f.paneGetError = &HerdrError{Code: "pane_not_found"}
			}

			interrupts := 0
			sp.s.herdr.remote["node"] = &Machine{ID: "node", Online: true, conn: &herdrConn{dial: f.dial},
				client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					var body struct{ Thread string }
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						return nil, err
					}
					if req.Method != http.MethodPost || req.URL.Path != "/api/codex/interrupt" || body.Thread != w.Session {
						t.Errorf("unexpected interrupt: %s %s %+v", req.Method, req.URL.Path, body)
					}
					interrupts++
					return &http.Response{StatusCode: tc.status, Status: http.StatusText(tc.status), Body: io.NopCloser(strings.NewReader("{}"))}, nil
				})},
			}

			err := sp.s.stopWorker(t.Context(), w.Name)
			wantStopped := tc.status == http.StatusOK
			if interrupts != 1 || (err == nil) != wantStopped || w.Stopped != wantStopped || w.Ended != wantStopped || f.count("pane.close") != 0 {
				t.Fatalf("interrupts=%d, stop error=%v, worker=%+v, closes=%d", interrupts, err, w, f.count("pane.close"))
			}
		})
	}
}

func TestStopWorkerExplainsBackgroundTerminal(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{Name: "job", Kind: "codex", Status: "done", Thread: mainThread, WorkspaceID: "w-job"}
	w.PaneID = f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
	p := f.panes[w.PaneID]
	const footer = "1 background terminal running · /ps to view · /stop to close"
	const other = "2 background terminals running · /ps to view · /stop to close"
	p.status, p.screen = "done", footer+"\n"+other+"\n"+workerIdleScreen(w.Kind)
	sp.st.Workers[w.Name] = w

	err := sp.s.stopWorker(t.Context(), w.Name)
	if err == nil || !strings.Contains(err.Error(), footer+" / "+other) || w.Stopped || f.count("pane.close") != 0 || len(p.sentKeys) != 0 {
		t.Fatalf("stop result = %v, stopped = %v, closes = %d, keys = %v", err, w.Stopped, f.count("pane.close"), p.sentKeys)
	}
}

func TestBotAgentRetirementKeepsUserPane(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{Name: "job", Kind: "claude", Thread: mainThread, Status: "idle", WorkspaceID: "w-job"}
	jobPane := f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
	userPane := w.WorkspaceID + ":p2"
	f.panes[userPane] = &fakePane{ws: w.WorkspaceID, name: "human", kind: "claude", status: "working"}
	f.panes[jobPane].screen = workerIdleScreen(w.Kind)
	w.PaneID = jobPane
	sp.st.Workers[w.Name] = w
	sp.retireBotAgentLocked(w)

	sp.finishBotAgentRetirements(t.Context(), map[string]bool{"": true})

	if !w.Ended || w.EndedAt.IsZero() || w.BotAgentRetiring || f.panes[jobPane] != nil || f.panes[userPane] == nil {
		t.Fatalf("retirement left unexpected state: worker=%+v panes=%v", w, f.panes)
	}
}

func workerIdleScreen(kind string) string {
	switch kind {
	case "codex":
		return "› \x1b[2mAsk Codex to do anything\x1b[0m"

	case "agy":
		return "│ > \x1b[2mType your message...\x1b[0m │"
	default:
		return "────\n❯\n────"
	}
}

func TestWorkerStopInterruptsTurn(t *testing.T) {
	dialog := strings.Replace(agyTrust, "Accessing workspace:", "Workspace approval:", 1)
	for _, tc := range []struct {
		name, kind, status, screen                                string
		folderGate, remainsBlocked, startsTurn, slowView, protect bool
	}{
		{name: "working", kind: "claude", status: "working", screen: workerIdleScreen("claude")},
		{name: "Claude suggestion", kind: "claude", status: "idle", screen: "────\n❯ \x1b[7mT\x1b[0m\x1b[2mry\x1b[0m\n────"},
		{name: "Agy trust gate", kind: "agy", status: "blocked", screen: agyTrust, folderGate: true},
		{name: "Agy option dismissed", kind: "agy", status: "blocked", screen: dialog},
		{name: "Agy option starts a turn", kind: "agy", status: "blocked", screen: dialog, startsTurn: true},
		{name: "Agy option starts a turn after slow view", kind: "agy", status: "blocked", screen: dialog, startsTurn: true, slowView: true},
		{name: "Agy option still visible", kind: "agy", status: "blocked", screen: dialog, remainsBlocked: true},
		{name: "Agy draft while marked blocked", kind: "agy", status: "blocked", screen: "> do not discard my draft", protect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			w := &Worker{Name: "job", Kind: tc.kind, Thread: mainThread, Status: tc.status,
				WorkspaceID: "w-job", Session: "original-session"}
			w.PaneID = f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
			p := f.panes[w.PaneID]
			p.status, p.screen = tc.status, tc.screen
			if tc.slowView {
				delayed := false
				sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
					if !delayed && f.count("pane.send_keys") == 1 {
						delayed = true
						if err := sleepCtx(ctx, 3100*time.Millisecond); err != nil {
							return nil, err
						}
					}
					return f.dial(ctx)
				}
			}
			p.onKeys = func(keys []string) {
				if len(keys) == 1 && keys[0] == "esc" && !tc.remainsBlocked {
					if tc.startsTurn && len(p.sentKeys) == 1 {
						p.status, p.screen = "working", "Working…"
					} else {
						p.status, p.screen = "idle", workerIdleScreen(w.Kind)
					}
				}
			}
			sp.st.Workers[w.Name] = w

			err := sp.s.stopWorker(t.Context(), w.Name)
			if tc.protect {
				if err == nil || w.Stopped || len(p.sentKeys) != 0 || f.count("pane.close") != 0 {
					t.Fatalf("draft did not protect the pane: error=%v worker=%+v keys=%v", err, w, p.sentKeys)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantKeys := []string{"esc"}
			if tc.folderGate {
				wantKeys = nil
			} else if tc.startsTurn {
				wantKeys = append(wantKeys, "esc")
			}
			if !w.Stopped || f.count("pane.close") != 1 || !slices.Equal(p.sentKeys, wantKeys) {
				t.Fatalf("unexpected close or interrupt: %+v keys %v", w, p.sentKeys)
			}
		})
	}
}

func TestWorkerInputState(t *testing.T) {
	for _, tc := range []struct {
		kind, screen string
		empty        bool
	}{
		{"codex", workerIdleScreen("codex"), true},
		{"codex", "› \x1b[38;2;153;153;153mAsk Codex to do anything\x1b[0m", true},
		{"codex", "› \x1b[38;2;255;255;255mreal draft\x1b[0m", false},
		{"codex", "› drafted input", false},
		{"agy", "│ >                  │", true},
		{"agy", workerIdleScreen("agy"), true},
		{"agy", "> \x1b[2mAsk anything\x1b[0m", true},
		{"agy", "> \x1b[38;2;95;95;95mAsk anything\x1b[0m", true},
		{"agy", "> \x1b[38;2;95;95;120mcolored draft\x1b[0m", false},
		{"agy", "│ > drafted input       │", false},
		{"agy", "> Plan mode: research & plan only (shift+tab to cycle)", true},
		{"agy", "> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)", true},
		{"agy", "> Use plan mode (shift+tab to cycle)", false},
		{"agy", "────\n> Plan mode: research & plan only\n  (shift+tab to cycle)\n────\n? for shortcuts", true},
		{"agy", "────\n> Plan mode: research & plan only (shift+tab to cycle)\n  my draft\n────", false},
		{"claude", "────\n❯ \x1b[7mT\x1b[0;38;5;8mry\x1b[0m\n────", true},
		{"claude", "────\n❯ \x1b[7mT\x1b[0;90;22mry\x1b[0m\n────", true},
		{"claude", "────\n❯\u00a0\x1b[0m\x1b[38;2;95;95;95mrun add.py with 2 and 3\x1b[0m\n────", true},
		{"claude", "────\n❯\u00a0\x1b[38;2;153;153;153mrun tests\x1b[0m\n────", true},
		{"claude", "────\n❯\u00a0\x1b[38:2::95:95:95mrun tests\x1b[0m\n────", true},
		{"claude", "────\n❯\u00a0\x1b[38;5;245mrun tests\x1b[0m\n────", true},
		{"claude", "────\n❯\u00a0\x1b[38;5;102mrun tests\x1b[0m\n────", true},
		{"claude", "────\n❯\u00a0\x1b[38;2;255;255;255mrun tests\x1b[0m\n────", false},
		{"claude", "────\n❯\u00a0\x1b[38;2;95;95;120mrun tests\x1b[0m\n────", false},
		{"claude", "────\n❯\u00a0fix it\n────", false},
		{"claude", "────\n❯ \x1b[7md\x1b[0mraft\n────", false},
	} {
		if got, found := workerInputState(tc.screen, tc.kind); !found || got != tc.empty {
			t.Errorf("%s input %q: empty=%t found=%t", tc.kind, tc.screen, got, found)
		}
	}
}

func TestStoppedUnpublishedLaunchRetriesClose(t *testing.T) {
	for _, code := range []string{"agent_not_ready", "fixture_name_error"} {
		t.Run(code, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			f.startError = &HerdrError{Code: code}
			f.closeError = &HerdrError{Code: "close_failed"}
			created, release := make(chan struct{}), make(chan struct{})
			releaseCreate := sync.OnceFunc(func() { close(release) })
			defer releaseCreate()
			f.onCreate = func(*fakePane) {
				f.panes["wN1:p2"] = &fakePane{ws: "wN1", kind: "claude", status: "working"}
				close(created)
				<-release
			}
			w, started, err := sp.Spawn(SpawnSpec{Name: "job", Kind: "claude", Conv: "test", Cwd: sp.s.home, Resume: "fixture-session"})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-created:
			case <-time.After(5 * time.Second):
				t.Fatal("workspace did not start creating")
			}
			if err := sp.s.stopWorker(t.Context(), w.Name); err != nil {
				t.Fatal(err)
			}
			releaseCreate()
			select {
			case err := <-started:
				if err == nil {
					t.Fatal("stopped launch reported success")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("launch did not settle")
			}
			if !w.launchCleanupPending() {
				t.Fatalf("failed close lost the cleanup address: %+v", w)
			}
			if _, err := sp.resumeFrom(w.Name); err == nil {
				t.Fatal("resume was allowed while the first pane still existed")
			}
			f.mu.Lock()
			f.closeError = nil
			f.mu.Unlock()
			sp.finishLaunchCleanup(t.Context(), map[string]bool{"": true})
			if w.launchCleanupPending() || f.panes["wN1:p1"] != nil || f.panes["wN1:p2"] == nil {
				t.Fatalf("retry lost or closed the wrong pane: %+v", w)
			}
			if _, err := sp.resumeFrom(w.Name); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnpublishedLaunchCleanupKeepsDifferentUnnamedAgent(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{Name: "job", Kind: "claude", WorkspaceID: "w-job", Ended: true, Stopped: true}
	pane := f.add(w.WorkspaceID, "replacement", "", "agy", sp.s.home)
	sp.st.Workers[w.Name] = w

	sp.finishLaunchCleanup(t.Context(), map[string]bool{"": true})

	if !w.launchCleanupPending() || f.panes[pane] == nil || f.count("pane.close") != 0 {
		t.Fatalf("retry closed a different unnamed agent or forgot the original address: %+v", w)
	}
}

func TestWorkerStopUsesCorrectedCodexSession(t *testing.T) {
	_, sp, pane := simAgent(t)
	pane.kind = "codex"
	w := Worker{Name: pane.name, Kind: "codex", PaneID: "wA:p1", WorkspaceID: pane.ws,
		FirstSession: "old-title-candidate", Session: "confirmed-session"}
	pane.log = "confirmed-session.jsonl"
	if _, _, err := sp.s.workerStopView(t.Context(), w, w.PaneID); err != nil {
		t.Fatalf("corrected session rejected: %v", err)
	}
	for _, id := range []string{"old-title-candidate", "third-party"} {
		pane.log = id + ".jsonl"
		if _, _, err := sp.s.workerStopView(t.Context(), w, w.PaneID); err == nil {
			t.Fatalf("unrelated session %q passed stop validation", id)
		}
	}
}

func TestStopWorkerDuringTurnSettleOnlyKeepsObservedBackground(t *testing.T) {
	for _, tc := range []struct {
		name string
		hash string
		keep bool
	}{
		{"settle wait without a footer", "", false},
		{"footer seen before the hint covered it", "bg-1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			now := time.Now()
			w := &Worker{Name: "job", Kind: "claude", Status: "done", Thread: mainThread, WorkspaceID: "w-job",
				Background: &workerBackgroundWait{Hash: tc.hash, Since: now, clearAt: now}}
			w.PaneID = f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
			f.panes[w.PaneID].status, f.panes[w.PaneID].screen = "done", workerIdleScreen(w.Kind)
			sp.st.Workers[w.Name] = w

			err := sp.s.stopWorker(t.Context(), w.Name)
			if kept := err != nil; kept != tc.keep || w.Stopped == tc.keep {
				t.Fatalf("stop = %v, stopped = %v, want kept %v", err, w.Stopped, tc.keep)
			}
		})
	}
}

// A settled worker whose footer still counts a shell closes once no process
// runs under the agent; a live child keeps the pane.
func TestStopWorkerChecksShellFooterAgainstProcesses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cmd     string
		keepJob bool
	}{
		{name: "footer left after the shell exited", cmd: "exec sleep 30"},
		{name: "shell still running", cmd: "sleep 30 & wait", keepJob: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := exec.Command("sh", "-c", tc.cmd)
			agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := agent.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				syscall.Kill(-agent.Process.Pid, syscall.SIGKILL)
				agent.Wait()
			})
			// Let sh start its child before the stop reads the process table.
			time.Sleep(200 * time.Millisecond)

			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			w := &Worker{Name: "job", Kind: "claude", Thread: mainThread, Status: "done",
				WorkspaceID: "w-job", Session: "original-session"}
			jobPane := f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
			p := f.panes[jobPane]
			p.status = "done"
			p.screen = "────\n❯\n────\n⏵⏵ bypass permissions on · 1 shell"
			p.shellPID, p.foregroundPID, p.fgGroup, p.foregroundName = 1, agent.Process.Pid, agent.Process.Pid, "claude"
			w.PaneID = jobPane
			sp.st.Workers[w.Name] = w

			err := sp.s.stopWorker(t.Context(), w.Name)
			if (err != nil) != tc.keepJob || (f.panes[jobPane] != nil) != tc.keepJob {
				t.Fatalf("stop: %v, pane kept %v, want kept %v", err, f.panes[jobPane] != nil, tc.keepJob)
			}
		})
	}
}

func TestShellOnlyFooter(t *testing.T) {
	for footer, want := range map[string]bool{
		"⏵⏵ bypass permissions on · 1 shell":                 true,
		"Opus 4.6 · 2 shells · esc to interrupt":             true,
		"⏵⏵ bypass permissions on · 1 background task":       false,
		"⏵⏵ bypass permissions on · 1 shell · 1 local agent": false,
		"Opus 4.6 · 1 shell · 1 background shell":            true,
		"": false,
	} {
		if got := shellOnlyFooter(footer); got != want {
			t.Errorf("shellOnlyFooter(%q) = %v, want %v", footer, got, want)
		}
	}
}

// The hub asks a node to count the agent's children for a remote worker.
func TestNodeChildProcessesCountsDescendants(t *testing.T) {
	agent := exec.Command("sh", "-c", "sleep 30 & wait")
	agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		syscall.Kill(-agent.Process.Pid, syscall.SIGKILL)
		agent.Wait()
	})
	time.Sleep(200 * time.Millisecond)
	s := &Server{}
	req := httptest.NewRequest(http.MethodGet, nodeChildProcsPath+"?pid="+strconv.Itoa(agent.Process.Pid), nil)
	got := httptest.NewRecorder()
	s.NodeRoutes().ServeHTTP(got, req)
	var body struct{ Count int }
	if err := json.Unmarshal(got.Body.Bytes(), &body); got.Code != http.StatusOK || err != nil || body.Count != 1 {
		t.Fatalf("status %d body %s: want one child", got.Code, got.Body.String())
	}
}

// startChildless runs a process with no children to stand for a settled agent.
func startChildless(t *testing.T) int {
	t.Helper()
	agent := exec.Command("sleep", "30")
	agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		syscall.Kill(-agent.Process.Pid, syscall.SIGKILL)
		agent.Wait()
	})
	return agent.Process.Pid
}

// The real lifecycle: a finished turn whose footer still counts a dead shell
// starts a background wait. The wait does not take that footer for work, it
// settles, and the worker stops — also when an earlier tick recorded it.
func TestShellFooterOutlivingItsShellNeitherWaitsNorBlocksStop(t *testing.T) {
	const footer = "⏵⏵ bypass permissions on · 1 shell"
	setup := func(t *testing.T) (*Super, *fakeHerdr, *Worker, string) {
		pid := startChildless(t)
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		w := &Worker{Name: "job", Kind: "claude", Thread: mainThread, Status: "done",
			WorkspaceID: "w-job", Session: "original-session", CreatedAt: time.Now().Add(-time.Minute)}
		pane := f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
		p := f.panes[pane]
		p.status, p.screen, p.detection = "done", "────\n❯\n────\n"+footer, footer
		p.shellPID, p.foregroundPID, p.fgGroup, p.foregroundName = 1, pid, pid, "claude"
		w.PaneID = pane
		sp.st.Workers[w.Name] = w
		return sp, f, w, pane
	}

	t.Run("wait settles", func(t *testing.T) {
		sp, _, w, _ := setup(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }
		w.Background = newWorkerBackgroundWait(w, now)
		if !sp.workerWaiting(t.Context(), w) {
			t.Fatal("the footer grace ended at once")
		}
		if w.Background.Hash != "" {
			t.Fatalf("a dead shell's footer was recorded as background work: %+v", w.Background)
		}
		now = now.Add(backgroundFooterGrace + time.Second)
		if sp.workerWaiting(t.Context(), w) {
			t.Fatal("still waiting on a shell that is gone")
		}
	})

	t.Run("recorded footer does not block stop", func(t *testing.T) {
		sp, f, w, pane := setup(t)
		w.Background = &workerBackgroundWait{Hash: progressHash(footer), Since: time.Now()}
		if err := sp.s.stopWorker(t.Context(), w.Name); err != nil || f.panes[pane] != nil {
			t.Fatalf("stop: %v, pane kept %v", err, f.panes[pane] != nil)
		}
	})
}

// A foreground program that left the process table between the two reads has
// unknown children: the check fails rather than reporting none.
func TestLocalChildProcsOfAMissingProcessIsUnknown(t *testing.T) {
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	if n, err := localChildProcs(t.Context(), gone.Process.Pid); err == nil {
		t.Fatalf("children of an exited process = %d, want an error", n)
	}
}
