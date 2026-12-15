package duomu

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRouterSelectionUsesDestinationAndAlias(t *testing.T) {
	running := [2]string{"", "medium"}
	sp := &Super{
		st:             &State{Settings: Settings{RouterKind: "claude", RouterMachine: "old", RouterAlias: "review"}},
		routerLaunched: &routerLaunch{Machine: "old", Alias: "review"},
		routerRun:      &running,
	}
	machine := "old"
	req := routerSwitchRequest{Kind: "claude", Machine: &machine, Alias: "review", Effort: "medium"}
	if target := sp.routerSelectionLocked(req); !sp.sameRouterSelectionLocked(target) {
		t.Fatalf("same alias and machine should match the running options, got %+v", target)
	}
	machine = "new"
	req.Model = "ignored-model"
	target := sp.routerSelectionLocked(req)
	if target.Model != "" || sp.sameRouterSelectionLocked(target) {
		t.Fatalf("same alias on another computer must switch and own its model, got %+v", target)
	}
	sp.selectAgentLocked(target)
	if s := sp.st.Settings; s.RouterMachine != machine || s.RouterAlias != req.Alias || s.RouterModel != "" || s.RouterEffort != req.Effort {
		t.Fatalf("saved settings: machine=%q alias=%q model=%q effort=%q", s.RouterMachine, s.RouterAlias, s.RouterModel, s.RouterEffort)
	}
	req.Alias = ""
	plain := sp.routerSelectionLocked(req)
	if plain.Alias != "" || plain.Model != req.Model {
		t.Fatalf("clearing alias should keep the explicitly selected model, got %+v", plain)
	}
}

func TestRouterSwitchKeepsLaunchArgsOnAnotherComputer(t *testing.T) {
	sp := &Super{st: &State{Settings: Settings{RouterKind: "claude", RouterMachine: "old", RouterArgs: []string{"--permission-mode", "plan"}}}}
	machine := "new"
	req := routerSwitchRequest{Kind: "claude", Machine: &machine}
	target := sp.routerSelectionLocked(req)
	if strings.Join(target.Args, " ") != "--permission-mode plan" {
		t.Fatalf("lost the existing launch args: %v", target.Args)
	}
	sp.st.Settings.RouterArgs[1] = "default"
	if sp.routerSwitchSourceLocked(target) {
		t.Fatal("a later edit of the launch args did not invalidate the switch")
	}
	req.Alias = "custom"
	if target := sp.routerSelectionLocked(req); len(target.Args) != 0 {
		t.Fatalf("alias should bring its own arguments: %v", target.Args)
	}
}

func TestRouterSwitchRejectsOfflineDestination(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.setRouterOn("old", "")
	sp.st.Settings.RouterMachine = "old"
	for _, target := range []string{"new", "old"} {
		w := requestTestRouterSwitch(sp, target)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "电脑离线") ||
			sp.routerSwitch != nil || sp.st.Settings.RouterMachine != "old" || f.count("workspace.create") != 0 {
			t.Fatalf("switch to %s: %d %s", target, w.Code, w.Body)
		}
	}
	sp.s.herdr.local.conn.dial = func(context.Context) (net.Conn, error) {
		return nil, errors.New("destination herdr did not answer")
	}
	w := requestTestRouterSwitch(sp, "")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "目标电脑未响应") ||
		sp.routerSwitch != nil || sp.st.Settings.RouterMachine != "old" {
		t.Fatalf("switch to an unresponsive hub: %d %s", w.Code, w.Body)
	}
}

func TestRouterSwitchSkipsUnrelatedComputer(t *testing.T) {
	for _, target := range []string{"", "target"} {
		t.Run("machine="+target, func(t *testing.T) {
			source, destination, unrelated := newFakeHerdr(t), newFakeHerdr(t), newFakeHerdr(t)
			sp := newRouterTestSuper(t, source)
			h := sp.s.herdr
			pane := source.add("old", routerLabel, "", "claude", sp.routerDir())
			source.panes[pane].log = "old-session.jsonl"
			h.Remember(pane, routerName)
			h.attach(&Machine{ID: "target", Name: "target", Online: true, conn: &herdrConn{dial: destination.dial}})
			workerDir := t.TempDir()
			worker := unrelated.add("worker", "", "worker", "claude", workerDir)
			node := &Machine{ID: "unrelated", Name: "unrelated", Online: true, conn: &herdrConn{dial: unrelated.dial}}
			h.attach(node)
			if _, err := h.Agents(t.Context()); err != nil {
				t.Fatal(err)
			}

			called := make(chan struct{}, 1)
			node.conn = &herdrConn{dial: func(ctx context.Context) (net.Conn, error) {
				called <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			}}
			sourceLists, targetLists := source.count("agent.list"), destination.count("agent.list")
			start := time.Now()
			w := requestTestRouterSwitch(sp, target)
			t.Logf("switch returned HTTP %d in %v", w.Code, time.Since(start))

			if len(called) != 0 {
				t.Error("switch contacted the unrelated computer")
			}
			wantTargetLists := targetLists
			if target != "" {
				wantTargetLists++
			}
			if source.count("agent.list") != sourceLists+1 || destination.count("agent.list") != wantTargetLists {
				t.Error("switch should list each involved computer once")
			}
			if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"handover":true`) ||
				sp.routerSwitch == nil || sp.routerSwitch.pane != pane || sp.routerSwitch.session != "old-session" {
				t.Fatalf("switch should reserve handover of the source Router: %d %s", w.Code, w.Body)
			}
			wantWorker := join(worker, node.ID)
			if got := h.listedPaneOfName("worker"); got != wantWorker {
				t.Errorf("cached worker pane = %q, want %q", got, wantWorker)
			}
			if got := h.listedPaneAt(agentLocation{"worker", node.ID, workerDir}); got != wantWorker {
				t.Errorf("cached worker pane at location = %q, want %q", got, wantWorker)
			}
		})
	}
}

func requestTestRouterSwitch(sp *Super, machine string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	body := `{"kind":"claude","machine":` + strconv.Quote(machine) + `,"confirm":true}`
	sp.s.superSwitchAgent(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	return w
}

func TestPausingDeliveryCancelsWaitingRouterSwitch(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
	f.panes[pane].sim = true
	f.panes[pane].log = filepath.Join(t.TempDir(), "old-session.jsonl")
	if err := os.WriteFile(f.panes[pane].log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sp.st.Settings.RouterModel = "old-model"
	w := requestTestRouterSwitch(sp, "")
	if w.Code != http.StatusAccepted || sp.routerSwitch == nil {
		t.Fatalf("switch: %d %s", w.Code, w.Body)
	}
	sp.st.Settings.Paused = true
	sp.tick(t.Context())
	if sp.routerSwitch != nil || sp.handover != nil || f.count("workspace.close") != 0 ||
		!strings.Contains(chatEvents(sp), "已暂停投递") {
		t.Fatalf("waiting switch should cancel on pause: %s", chatEvents(sp))
	}
}

func TestPausingDeliveryLetsStartedRouterHandoverFinish(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
	f.panes[pane].sim = true
	f.panes[pane].log = filepath.Join(t.TempDir(), "old-session.jsonl")
	if err := os.WriteFile(f.panes[pane].log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w := requestTestRouterSwitch(sp, "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("switch: %d %s", w.Code, w.Body)
	}
	sp.tick(t.Context())
	if sp.handover == nil {
		t.Fatal("handover did not start")
	}
	sp.handover.at = time.Now().Add(-6 * time.Second)
	f.panes[pane].status = "idle"
	f.panes[pane].completionSeq++
	sp.st.Settings.Paused = true
	sp.tick(t.Context())
	if sp.routerSwitch != nil || sp.handover != nil {
		t.Fatal("started handover should finish while delivery is paused")
	}
	launchRouter(t, sp)
	if f.count("workspace.close") != 1 || f.count("agent.start") != 1 || !sp.st.Settings.Paused {
		t.Fatal("handover should replace the old session and leave delivery paused")
	}
}

func TestRouterSwitchHandover(t *testing.T) {
	isolateHistory(t)
	tests := []struct {
		name        string
		action      string
		wantCancel  string
		wantPrompt  bool
		wantLaunch  bool
		wantFailure bool
	}{
		{name: "completion sequence starts destination", action: "complete", wantPrompt: true, wantLaunch: true},
		{name: "selected launch fails after close", action: "fail launch", wantPrompt: true, wantLaunch: true, wantFailure: true},
		{name: "unanswered source can return", action: "missed tick", wantPrompt: true, wantLaunch: true},
		{name: "answered source is gone", action: "left", wantLaunch: true},
		{name: "pane changed", action: "replace pane", wantCancel: "原会话或启动设置已变更，请重试"},
		{name: "session changed", action: "replace session", wantCancel: "原会话或启动设置已变更，请重试"},
		{name: "settings changed before prompt", action: "change model", wantCancel: "原会话或启动设置已变更，请重试"},
		{name: "settings changed during handover", action: "change effort", wantPrompt: true, wantCancel: "原会话或启动设置已变更，请重试"},
		{name: "waiting expires while offline", action: "queue timeout", wantCancel: "等待交接超时"},
		{name: "handover expires while offline", action: "handover timeout", wantPrompt: true, wantCancel: "没有等到原会话"},
		{name: "prompt rejected", action: "prompt error", wantPrompt: true, wantCancel: "无法把交接请求"},
		{name: "restart cannot interrupt switch", action: "restart"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("wOld", routerLabel, routerName, "claude", sp.routerDir())
			oldPane := f.panes[pane]
			oldPane.sim = true
			a := liveAgent{Pane: pane, Kind: "claude", Status: "idle", Session: "old-session", CompletionSeq: 7}
			alive := map[string]liveAgent{routerName: a}
			local := map[string]bool{"": true}
			machine := ""
			target := sp.routerSelectionLocked(routerSwitchRequest{Kind: "claude", Machine: &machine, Model: "chosen-model", Effort: "high"})
			target.pane, target.session, target.requestedAt = pane, a.Session, time.Now()
			sp.routerSwitch = &target
			tick := func() { sp.checkHandover(ctx, alive, local, false) }

			switch tc.action {
			case "left":
				if err := sp.s.herdr.Call(ctx, "workspace.close", map[string]any{"workspace_id": oldPane.ws}, nil); err != nil {
					t.Fatal(err)
				}
				sp.checkHandover(ctx, nil, local, false)
				launchRouter(t, sp)
			case "replace pane":
				a.Pane = "wNew:p1"
				alive[routerName] = a
				tick()
			case "replace session":
				a.Session = "new-session"
				alive[routerName] = a
				tick()
			case "change model":
				sp.st.Settings.RouterModel = "saved-model"
				tick()
			case "prompt error":
				f.promptError = &HerdrError{Code: "agent_blocked", Message: "test prompt rejected"}
				tick()
			case "queue timeout":
				target.requestedAt = time.Now().Add(-routerSwitchWait)
				sp.checkHandover(ctx, nil, nil, true)
			case "restart":
				w := httptest.NewRecorder()
				sp.s.superRestartRouter(w, httptest.NewRequest(http.MethodPost, "/", nil))
				if w.Code != http.StatusConflict || sp.routerSwitch != &target || f.count("workspace.close") != 0 {
					t.Fatalf("restart while waiting: status=%d switch=%+v", w.Code, sp.routerSwitch)
				}
				return
			default:
				tick()
				if sp.handover == nil || sp.handover.completion != a.CompletionSeq || sp.handover.worked {
					t.Fatalf("handing over before completion: %+v", sp.handover)
				}
				if tc.action == "change effort" {
					sp.st.Settings.RouterEffort = "low"
					tick()
					break
				}
				if tc.action == "handover timeout" {
					sp.handover.at = time.Now().Add(-6 * time.Minute)
					sp.checkHandover(ctx, nil, nil, true)
					break
				}
				if tc.action == "missed tick" {
					sp.checkHandover(ctx, nil, map[string]bool{"other": true}, false)
					if sp.handover == nil || sp.routerSwitch != &target {
						t.Fatal("a missing list response cancelled the handover")
					}
				}
				if tc.wantFailure {
					f.createError = &HerdrError{Code: "test_start_failed", Message: "test launch failed"}
				}
				sp.handover.at = time.Now().Add(-6 * time.Second)
				a.CompletionSeq++
				alive[routerName] = a
				tick()
				launchRouter(t, sp)
			}

			if got := f.count("agent.prompt"); (got == 1) != tc.wantPrompt {
				t.Fatalf("prompts = %d, expected one: %t", got, tc.wantPrompt)
			}
			if tc.wantPrompt && tc.action != "prompt error" && (len(oldPane.said) != 1) {
				t.Fatal("prompt was not received")
			}
			if sp.routerSwitch != nil || sp.handover != nil {
				t.Fatalf("pending switch=%+v handover=%+v", sp.routerSwitch, sp.handover)
			}
			if tc.wantLaunch {
				if f.count("workspace.close") != 1 || f.count("workspace.create") != 1 {
					t.Fatalf("closed=%d created=%d", f.count("workspace.close"), f.count("workspace.create"))
				}
				sp.flush()
				saved, err := loadState(sp.db)
				if err != nil {
					t.Fatal(err)
				}
				if saved.Settings.RouterModel != target.Model || saved.Settings.RouterEffort != target.Effort {
					t.Fatalf("switch launch options were not saved: %+v", saved.Settings)
				}
				if tc.wantFailure {
					found := false
					for _, e := range saved.Entries {
						found = found || e.Tone == "error" && e.Ref == routerName && strings.Contains(e.Text, "test launch failed")
					}
					if !found || sp.routerProblem == "" {
						t.Fatalf("explicit launch failure not shown: problem=%q entries=%v", sp.routerProblem, saved.Entries)
					}
				} else if f.count("agent.start") != 1 || sp.routerProblem != "" {
					t.Fatal("replacement agent did not start")
				}
				return
			}
			if f.count("workspace.close") != 0 || f.count("agent.start") != 0 || sp.routerProblem != "" {
				t.Fatal("cancellation touched the original session or added recovery state")
			}
			if len(sp.st.Entries) == 0 || !strings.Contains(sp.st.Entries[len(sp.st.Entries)-1].Text, tc.wantCancel) {
				t.Fatalf("missing cancellation %q in %v", tc.wantCancel, sp.st.Entries)
			}
			if (tc.action == "change model" && sp.st.Settings.RouterModel != "saved-model") ||
				(tc.action == "change effort" && sp.st.Settings.RouterEffort != "low") {
				t.Fatal("cancellation overwrote settings")
			}
		})
	}
}

func TestExplicitRouterAliasStillRequiredAfterFailedLaunch(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	const alias = "selected-claude"
	sp.st.Settings.RouterAlias = alias
	sp.s.aliases.put("", aliasReport{RC: "~/.zshrc", Aliases: []LauncherAlias{{Name: alias, Kind: "claude"}}}, nil)
	f.createError = &HerdrError{Code: "test_start_failed", Message: "test launch failed"}

	sp.mu.Lock()
	sp.ensureRouterLocked(true, false)
	sp.mu.Unlock()
	launchRouter(t, sp)
	if sp.routerProblem == "" || !sp.routerLaunchLocked().StrictAlias {
		t.Fatalf("explicit alias failure was not reported and retained: %q, %+v", sp.routerProblem, sp.routerLaunchLocked())
	}

	// Simulate a hub reload and the alias ceasing to exist before a retry.
	sp.routerLaunched = nil
	sp.s.aliases.put("", aliasReport{}, nil)
	f.createError = nil
	sp.routerLaunchAt = time.Time{}
	launchRouter(t, sp)
	if f.count("agent.start") != 0 || sp.routerLaunchLocked().Alias != alias || !sp.routerLaunchLocked().StrictAlias {
		t.Fatalf("retry fell back to a plain agent: %+v", sp.routerLaunchLocked())
	}
}

func TestRouterSwitchSameRunningSettings(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
	old := f.panes[pane]
	old.sim = true
	old.log = filepath.Join(t.TempDir(), "old-session.jsonl")
	if err := os.WriteFile(old.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sp.setRouterRun([2]string{"running-model", "medium"})
	sp.st.Settings.RouterModel, sp.st.Settings.RouterEffort = "unapplied-model", "medium"
	sp.st.Settings.RouterArgs = []string{"--verbose"}
	body := `{"kind":"claude","machine":"","model":"running-model","effort":"medium","confirm":true}`
	request := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		sp.s.superSwitchAgent(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		return w
	}
	if w := request(); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "重启后生效") ||
		sp.routerSwitch != nil || sp.st.Settings.RouterModel != "unapplied-model" ||
		!slices.Equal(sp.st.Settings.RouterArgs, []string{"--verbose"}) {
		t.Fatalf("same selection replaced pending settings: %d %s", w.Code, w.Body)
	}
	sp.st.Settings.RouterModel = "running-model"
	w := request()
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"handover":true`) ||
		sp.routerSwitch == nil || !sp.routerSwitch.restart || !sp.routerSwitch.useSavedSettings {
		t.Fatalf("same running options did not request a fresh session: %d %s", w.Code, w.Body)
	}
	queued := sp.Ingest("chat", mainThread, "you", "wait for new Router", "", routerName, "")
	sp.tick(t.Context())
	if sp.handover == nil || queued.Status != "queued" {
		t.Fatal("queued work should wait while a manual handover starts")
	}
	sp.handover.at = time.Now().Add(-6 * time.Second)
	sp.checkHandover(t.Context(), map[string]liveAgent{routerName: {
		Pane: pane, Kind: "claude", Status: "idle", Session: "old-session", CompletionSeq: 1,
	}}, map[string]bool{"": true}, true)
	launchRouter(t, sp)
	if len(old.said) != 1 || !strings.Contains(old.said[0], "requested a fresh session") ||
		f.count("workspace.close") != 1 || f.count("agent.start") != 1 ||
		*sp.routerRunLocked() != [2]string{"running-model", "medium"} {
		t.Fatal("same-option handoff did not reopen using the selected running options")
	}
}

func TestRouterDeliveryIgnoresSameNameOnAnotherComputer(t *testing.T) {
	f, old := newFakeHerdr(t), newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("wNew", routerLabel, routerName, "claude", sp.routerDir())
	f.panes[pane].sim = true
	oldPane := old.add("wOld", routerLabel, routerName, "claude", t.TempDir())
	old.panes[oldPane].sim = true
	sp.s.herdr.attach(&Machine{ID: "old", Online: true, conn: &herdrConn{dial: old.dial}})
	tr := sp.Ingest("chat", mainThread, "you", "deliver here", "", routerName, "")
	sp.tick(t.Context())
	if tr.Status != "delivered" || sp.routerTurn == nil || sp.routerTurn.Pane != pane ||
		len(old.panes[oldPane].said) != 0 {
		t.Fatalf("delivery did not use the current Router: status=%s turn=%+v", tr.Status, sp.routerTurn)
	}
}

func requestTestRouterSwitchBody(sp *Super, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	sp.s.superSwitchAgent(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	return w
}

func TestRouterSwitchQueuesWhileBusyOrUnsettledAndHandsOverAfterSettle(t *testing.T) {
	isolateHistory(t)
	binCache.Store("codex", "/usr/bin/true")
	t.Cleanup(func() { binCache.Delete("codex") })

	for _, scenario := range []string{"working", "idle unsettled", "settle error skips handover", "first turn acquires session"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.DreamAt = "off"
			pane := f.add("wOld", routerLabel, routerName, "claude", sp.routerDir())
			old := f.panes[pane]
			old.sim = true
			sessionLog := filepath.Join(t.TempDir(), "old-session.jsonl")
			if err := os.WriteFile(sessionLog, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if scenario != "first turn acquires session" {
				old.log = sessionLog
			}

			if scenario != "first turn acquires session" {
				first := sp.Ingest("chat", mainThread, "you", "active work", "", routerName, "")
				sp.tick(t.Context())
				if first.Status != "delivered" || sp.routerTurn == nil {
					t.Fatalf("setup turn failed: status=%s turn=%+v", first.Status, sp.routerTurn)
				}
			}
			if scenario != "idle unsettled" {
				old.status = "working"
			}

			w := requestTestRouterSwitchBody(sp, `{"kind":"codex","machine":"","confirm":true}`)
			if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"handover":true`) ||
				!strings.Contains(w.Body.String(), `"waiting":true`) || sp.routerSwitch == nil {
				t.Fatalf("switch should queue while busy/unsettled: %d %s", w.Code, w.Body)
			}

			queued := sp.Ingest("chat", mainThread, "you", "wait for new Router", "", routerName, "")
			sp.tick(t.Context())
			if sp.handover != nil || f.count("workspace.close") != 0 || queued.Status != "queued" {
				t.Fatalf("queued switch started early or delivered new work: handover=%+v closed=%d queued=%s",
					sp.handover, f.count("workspace.close"), queued.Status)
			}

			if scenario == "first turn acquires session" {
				old.status = "idle"
				old.log = sessionLog
				sp.tick(t.Context())
				if sp.handover == nil || sp.routerSwitch == nil || sp.routerSwitch.session != "old-session" {
					t.Fatalf("first turn session was not bound for handover: handover=%+v switch=%+v events=%s",
						sp.handover, sp.routerSwitch, chatEvents(sp))
				}
				sp.handover.at = time.Now().Add(-6 * time.Second)
				old.status = "idle"
				old.completionSeq++
				sp.tick(t.Context())
				launchRouter(t, sp)
				if f.count("workspace.close") != 1 || f.count("agent.start") != 1 || sp.st.Settings.RouterKind != "codex" {
					t.Fatalf("switch did not complete: closed=%d started=%d kind=%q",
						f.count("workspace.close"), f.count("agent.start"), sp.st.Settings.RouterKind)
				}
				return
			}

			ageRouterTurn(t, sp, false)
			old.status = "idle"
			if scenario == "settle error skips handover" {
				promptsBefore := f.count("agent.prompt")
				old.sim = false
				old.screen = "429\n❯"
				sp.tick(t.Context())
				launchRouter(t, sp)
				if f.count("agent.prompt") != promptsBefore || f.count("workspace.close") != 1 ||
					f.count("agent.start") != 1 || sp.st.Settings.RouterKind != "codex" ||
					sp.routerSwitch != nil || sp.handover != nil {
					t.Fatalf("failed turn during queued switch did not skip handover cleanly: prompts=%d->%d closed=%d started=%d kind=%q switch=%+v handover=%+v",
						promptsBefore, f.count("agent.prompt"), f.count("workspace.close"), f.count("agent.start"), sp.st.Settings.RouterKind, sp.routerSwitch, sp.handover)
				}
				return
			}

			old.screen = "❯"
			sp.tick(t.Context())
			if sp.routerTurn != nil || sp.handover == nil || queued.Status != "queued" {
				t.Fatalf("turn did not settle into handover: turn=%+v handover=%+v queued=%s", sp.routerTurn, sp.handover, queued.Status)
			}
			sp.handover.at = time.Now().Add(-6 * time.Second)
			old.status = "idle"
			old.completionSeq++
			sp.tick(t.Context())
			launchRouter(t, sp)
			if f.count("workspace.close") != 1 || f.count("agent.start") != 1 ||
				sp.st.Settings.RouterKind != "codex" || sp.routerSwitch != nil || sp.handover != nil {
				t.Fatalf("queued switch did not complete: closed=%d started=%d kind=%q switch=%+v handover=%+v",
					f.count("workspace.close"), f.count("agent.start"), sp.st.Settings.RouterKind, sp.routerSwitch, sp.handover)
			}
		})
	}
}

func TestRouterSwitchOverwritesQueuedTargetUntilHandoverStarts(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.DreamAt = "off"
	pane := f.add("wOld", routerLabel, routerName, "claude", sp.routerDir())
	old := f.panes[pane]
	old.sim = true
	old.status = "working"
	old.log = filepath.Join(t.TempDir(), "old-session.jsonl")
	if err := os.WriteFile(old.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	w1 := requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-a","confirm":true}`)
	if w1.Code != http.StatusAccepted || sp.routerSwitch == nil || sp.routerSwitch.Model != "model-a" {
		t.Fatalf("first switch: %d %s switch=%+v", w1.Code, w1.Body, sp.routerSwitch)
	}
	w2 := requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-b","confirm":true}`)
	if w2.Code != http.StatusAccepted || sp.routerSwitch == nil || sp.routerSwitch.Model != "model-b" {
		t.Fatalf("overwrite switch: %d %s switch=%+v", w2.Code, w2.Body, sp.routerSwitch)
	}
	queued := sp.routerSwitch
	origAt := time.Now().Add(-(routerSwitchWait - time.Minute))
	queued.requestedAt = origAt
	w3 := requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-b","confirm":true}`)
	if w3.Code != http.StatusAccepted || sp.routerSwitch != queued || !sp.routerSwitch.requestedAt.Equal(origAt) {
		t.Fatalf("idempotent switch should keep reservation and deadline: %d %s switch=%+v", w3.Code, w3.Body, sp.routerSwitch)
	}

	old.status = "idle"
	sp.tick(t.Context())
	if sp.handover == nil {
		t.Fatal("handover did not start after becoming idle")
	}
	w4 := requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-c","confirm":true}`)
	if w4.Code != http.StatusConflict || sp.routerSwitch == nil || sp.routerSwitch.Model != "model-b" {
		t.Fatalf("switch during active handover should conflict: %d %s switch=%+v", w4.Code, w4.Body, sp.routerSwitch)
	}

	sp.handover.at = time.Now().Add(-6 * time.Second)
	old.status = "idle"
	old.completionSeq++
	sp.tick(t.Context())
	launchRouter(t, sp)
	if f.count("workspace.close") != 1 || f.count("agent.start") != 1 || sp.st.Settings.RouterModel != "model-b" {
		t.Fatalf("latest target did not win: closed=%d started=%d model=%q",
			f.count("workspace.close"), f.count("agent.start"), sp.st.Settings.RouterModel)
	}
}

func TestRouterSwitchOverwriteClearsStaleQueueWhenRouterExits(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("wOld", routerLabel, routerName, "claude", sp.routerDir())
	f.panes[pane].status = "working"
	f.panes[pane].log = "old-session.jsonl"

	w1 := requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-a","confirm":true}`)
	if w1.Code != http.StatusAccepted || sp.routerSwitch == nil {
		t.Fatalf("first switch: %d %s", w1.Code, w1.Body)
	}
	if err := sp.s.herdr.Call(t.Context(), "workspace.close", map[string]any{"workspace_id": "wOld"}, nil); err != nil {
		t.Fatal(err)
	}
	w2 := requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-b","confirm":true}`)
	if w2.Code != http.StatusAccepted || !strings.Contains(w2.Body.String(), `"handover":false`) || sp.routerSwitch != nil {
		t.Fatalf("direct launch after exit should clear queued switch: %d %s switch=%+v", w2.Code, w2.Body, sp.routerSwitch)
	}
	launchRouter(t, sp)
	if f.count("agent.start") != 1 || sp.st.Settings.RouterModel != "model-b" {
		t.Fatalf("replacement did not launch latest target: started=%d model=%q", f.count("agent.start"), sp.st.Settings.RouterModel)
	}
}

func TestRouterSwitchSkipsHandoverDuringRejectedBackoff(t *testing.T) {
	isolateHistory(t)
	binCache.Store("codex", "/usr/bin/true")
	t.Cleanup(func() { binCache.Delete("codex") })

	for _, withDelivered := range []bool{false, true} {
		name := "rejected only"
		if withDelivered {
			name = "rejected with unsettled triggers"
		}
		t.Run(name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.DreamAt = "off"
			pane := f.add("wOld", routerLabel, routerName, "agy", sp.routerDir())
			old := f.panes[pane]
			old.sim = true
			old.log = filepath.Join(t.TempDir(), "old-session.jsonl")
			if err := os.WriteFile(old.log, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			f.onCreate = func(p *fakePane) { p.sim = true }

			var delivered *Trigger
			if withDelivered {
				delivered = sp.Ingest("chat", mainThread, "you", "earlier delivered work", "", routerName, "")
				sp.tick(t.Context())
				if delivered.Status != "delivered" || sp.routerTurn == nil {
					t.Fatalf("setup delivered turn failed: status=%s turn=%+v", delivered.Status, sp.routerTurn)
				}
			}

			rejected := sp.Ingest("chat", mainThread, "you", "rejected work", "", routerName, "")
			batch := []*Trigger{rejected}
			if !sp.beginDeliveryLocked(routerName, pane, batch, false) {
				t.Fatal("journal rejected delivery")
			}
			sp.deliveryRejectedLocked(routerName, pane, batch, "Send Message Error: Failed to start a conversation")
			if sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 1 || sp.routerTurn.Failed || !sp.routerTurn.RetryAt.After(time.Now()) {
				t.Fatalf("expected active rejected backoff turn, got %+v", sp.routerTurn)
			}

			promptsBefore := f.count("agent.prompt")
			w := requestTestRouterSwitchBody(sp, `{"kind":"codex","machine":"","confirm":true}`)
			if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"handover":false`) ||
				!strings.Contains(w.Body.String(), `"waiting":false`) || sp.routerSwitch == nil {
				t.Fatalf("switch during rejected backoff should skip handover: %d %s", w.Code, w.Body)
			}

			sp.tick(t.Context())
			launchRouter(t, sp)
			if f.count("agent.prompt") != promptsBefore || f.count("workspace.close") != 1 ||
				f.count("agent.start") != 1 || sp.st.Settings.RouterKind != "codex" {
				t.Fatalf("switch did not bypass handover: prompts=%d->%d closed=%d started=%d kind=%q",
					promptsBefore, f.count("agent.prompt"), f.count("workspace.close"), f.count("agent.start"), sp.st.Settings.RouterKind)
			}
			if withDelivered {
				if sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 0 || !slices.Equal(sp.routerTurn.Triggers, []string{delivered.ID}) {
					t.Fatalf("switch should preserve unsettled triggers while clearing rejected backoff: %+v", sp.routerTurn)
				}
				sp.tick(t.Context())
				if sp.routerTurn == nil || sp.routerTurn.Pane == pane ||
					len(f.panes[sp.routerTurn.Pane].said) == 0 || !strings.Contains(f.panes[sp.routerTurn.Pane].said[0], delivered.ID) {
					t.Fatalf("new Router did not immediately receive handoff for prior unsettled trigger: turn=%+v", sp.routerTurn)
				}
				return
			}
			if sp.routerTurn != nil {
				t.Fatalf("rejected-only turn should clear after switching away: %+v", sp.routerTurn)
			}
			sp.tick(t.Context())
			if rejected.Status != "delivered" || sp.routerTurn == nil || sp.routerTurn.Pane == pane {
				t.Fatalf("queued rejected message did not deliver immediately to new Router: status=%s turn=%+v", rejected.Status, sp.routerTurn)
			}
		})
	}
}

func TestRouterSwitchIdenticalRetryKeepsDeadline(t *testing.T) {
	isolateHistory(t)
	binCache.Store("agy", "/usr/bin/true")
	t.Cleanup(func() { binCache.Delete("agy") })

	for _, tc := range []struct {
		name   string
		first  func(*Super) *httptest.ResponseRecorder
		second func(*Super) *httptest.ResponseRecorder
		expect string // "keep" or "reset"
	}{
		{
			name:   "identical model retry keeps original deadline",
			first:  func(sp *Super) *httptest.ResponseRecorder { return requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-a","confirm":true}`) },
			second: func(sp *Super) *httptest.ResponseRecorder { return requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-a","confirm":true}`) },
			expect: "keep",
		},
		{
			name:   "normalized kind alias retry keeps original deadline",
			first:  func(sp *Super) *httptest.ResponseRecorder { return requestTestRouterSwitchBody(sp, `{"kind":"antigravity","machine":"","alias":"fast","confirm":true}`) },
			second: func(sp *Super) *httptest.ResponseRecorder { return requestTestRouterSwitchBody(sp, `{"kind":"agy","machine":"","alias":"fast","model":"ignored","confirm":true}`) },
			expect: "keep",
		},
		{
			name:   "duplicate restart-with-handover keeps original deadline",
			first:  requestSettingsRestart,
			second: requestSettingsRestart,
			expect: "keep",
		},
		{
			name:   "different target replaces reservation and deadline",
			first:  func(sp *Super) *httptest.ResponseRecorder { return requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-a","confirm":true}`) },
			second: func(sp *Super) *httptest.ResponseRecorder { return requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-b","confirm":true}`) },
			expect: "reset",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.s.aliases.put("", aliasReport{RC: "~/.zshrc", Aliases: []LauncherAlias{{Name: "fast", Kind: "agy"}}}, nil)
			pane := f.add("wOld", routerLabel, routerName, "claude", sp.routerDir())
			f.panes[pane].status = "working"
			f.panes[pane].log = "old-session.jsonl"

			w1 := tc.first(sp)
			if w1.Code != http.StatusAccepted || sp.routerSwitch == nil {
				t.Fatalf("first request: %d %s", w1.Code, w1.Body)
			}
			first := sp.routerSwitch
			origAt := time.Now().Add(-(routerSwitchWait - time.Minute))
			first.requestedAt = origAt

			w2 := tc.second(sp)
			if w2.Code != http.StatusAccepted || sp.routerSwitch == nil {
				t.Fatalf("second request: %d %s", w2.Code, w2.Body)
			}
			if tc.expect == "keep" {
				if sp.routerSwitch != first || !sp.routerSwitch.requestedAt.Equal(origAt) {
					t.Fatalf("identical retry reset reservation or deadline: got=%+v origAt=%v", sp.routerSwitch, origAt)
				}
				sp.mu.Lock()
				sp.expireAgentSwitchLocked(origAt.Add(routerSwitchWait))
				sp.mu.Unlock()
				if sp.routerSwitch != nil || !strings.Contains(chatEvents(sp), "等待交接超时") {
					t.Fatalf("switch did not expire at original deadline: switch=%+v events=%s", sp.routerSwitch, chatEvents(sp))
				}
				return
			}
			if sp.routerSwitch == first || !sp.routerSwitch.requestedAt.After(origAt) {
				t.Fatalf("new target did not replace reservation and deadline: got=%+v origAt=%v", sp.routerSwitch, origAt)
			}
			sp.mu.Lock()
			sp.expireAgentSwitchLocked(origAt.Add(routerSwitchWait))
			sp.mu.Unlock()
			if sp.routerSwitch == nil {
				t.Fatal("replacement target expired at superseded deadline")
			}
		})
	}
}

func TestRouterSwitchDirectLaunchAfterExitClearsRejectedBackoff(t *testing.T) {
	isolateHistory(t)

	for _, scenario := range []string{"rejected only", "rejected with unsettled triggers", "direct save failure", "move save failure", "workspace close failure preserves backoff"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.DreamAt = "off"
			sp.st.Settings.RouterModel = "initial-model"
			pane := f.add("wOld", routerLabel, routerName, "agy", sp.routerDir())
			old := f.panes[pane]
			old.sim = true
			old.log = filepath.Join(t.TempDir(), "old-session.jsonl")
			if err := os.WriteFile(old.log, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			f.onCreate = func(p *fakePane) { p.sim = true }

			var delivered *Trigger
			if scenario == "rejected with unsettled triggers" {
				delivered = sp.Ingest("chat", mainThread, "you", "earlier delivered work", "", routerName, "")
				sp.tick(t.Context())
				if delivered.Status != "delivered" || sp.routerTurn == nil {
					t.Fatalf("setup delivered turn failed: status=%s turn=%+v", delivered.Status, sp.routerTurn)
				}
			}

			rejected := sp.Ingest("chat", mainThread, "you", "rejected work", "", routerName, "")
			batch := []*Trigger{rejected}
			if !sp.beginDeliveryLocked(routerName, pane, batch, false) {
				t.Fatal("journal rejected delivery")
			}
			sp.deliveryRejectedLocked(routerName, pane, batch, "Send Message Error: Failed to start a conversation")
			if sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 1 || !sp.routerTurn.RetryAt.After(time.Now()) {
				t.Fatalf("expected rejected backoff turn, got %+v", sp.routerTurn)
			}

			w1 := requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-a","confirm":true}`)
			if w1.Code != http.StatusAccepted || sp.routerSwitch == nil {
				t.Fatalf("first switch: %d %s", w1.Code, w1.Body)
			}

			if scenario == "workspace close failure preserves backoff" {
				origRetryAt := sp.routerTurn.RetryAt
				f.closeError = &HerdrError{Code: "busy", Message: "refused close"}
				sp.tick(t.Context())
				if sp.st.Settings.RouterModel != "initial-model" || f.count("agent.start") != 0 || f.panes[pane] == nil ||
					sp.routerSwitch != nil || sp.handover != nil || !strings.Contains(chatEvents(sp), "无法关闭原会话") {
					t.Fatalf("close failure did not cancel cleanly: model=%q started=%d pane=%v switch=%+v events=%s",
						sp.st.Settings.RouterModel, f.count("agent.start"), f.panes[pane], sp.routerSwitch, chatEvents(sp))
				}
				if sp.routerTurn == nil || !slices.Equal(sp.routerTurn.Rejected, []string{rejected.ID}) || !sp.routerTurn.RetryAt.Equal(origRetryAt) {
					t.Fatalf("close failure lost in-memory rejected backoff: %+v", sp.routerTurn)
				}
				reopened := reopenRouterHub(t, sp)
				if reopened.routerTurn == nil || !slices.Equal(reopened.routerTurn.Rejected, []string{rejected.ID}) || !reopened.routerTurn.RetryAt.Equal(origRetryAt) {
					t.Fatalf("close failure lost persisted rejected backoff: %+v", reopened.routerTurn)
				}
				f.closeError = nil
				reopened.tick(t.Context())
				if got := reopened.st.trigger(rejected.ID); got == nil || got.Status != "queued" || len(old.said) != 0 {
					t.Fatalf("old Router received rejected message before RetryAt after close failure: trigger=%+v said=%d", got, len(old.said))
				}
				return
			}

			if scenario == "move save failure" {
				if _, err := sp.db.Exec(`CREATE TRIGGER reject_turn_update BEFORE UPDATE ON kv
					WHEN NEW.k = 'router_turn' BEGIN SELECT RAISE(ABORT, 'fixture'); END`); err != nil {
					t.Fatal(err)
				}
				sp.tick(t.Context())
				if sp.st.Settings.RouterModel != "initial-model" || f.count("workspace.close") != 1 || f.count("agent.start") != 0 ||
					sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 1 ||
					sp.routerSwitch == nil || !sp.routerSwitch.sourceClosed || sp.routerSwitch.pane != "" || sp.handover != nil {
					t.Fatalf("post-close save failure did not keep recoverable switch: model=%q closed=%d started=%d turn=%+v switch=%+v handover=%+v",
						sp.st.Settings.RouterModel, f.count("workspace.close"), f.count("agent.start"), sp.routerTurn, sp.routerSwitch, sp.handover)
				}
				// A second tick while SQLite still fails keeps waiting without launching old or new Router.
				sp.tick(t.Context())
				if f.count("workspace.close") != 1 || f.count("agent.start") != 0 || sp.routerSwitch == nil || !sp.routerSwitch.sourceClosed {
					t.Fatalf("repeated post-close save failure leaked launch or lost switch: closed=%d started=%d switch=%+v",
						f.count("workspace.close"), f.count("agent.start"), sp.routerSwitch)
				}
				// Once SQLite recovers, the next tick commits backoff cleanup and launches the target.
				if _, err := sp.db.Exec(`DROP TRIGGER reject_turn_update`); err != nil {
					t.Fatal(err)
				}
				sp.tick(t.Context())
				launchRouter(t, sp)
				if sp.st.Settings.RouterModel != "model-a" || f.count("workspace.close") != 1 || f.count("agent.start") != 1 ||
					sp.routerSwitch != nil || sp.handover != nil || sp.routerTurn != nil {
					t.Fatalf("switch did not recover after SQLite recovered: model=%q closed=%d started=%d switch=%+v handover=%+v turn=%+v",
						sp.st.Settings.RouterModel, f.count("workspace.close"), f.count("agent.start"), sp.routerSwitch, sp.handover, sp.routerTurn)
				}
				sp.tick(t.Context())
				if rejected.Status != "delivered" || sp.routerTurn == nil || sp.routerTurn.Pane == pane {
					t.Fatalf("queued rejected message did not deliver immediately after recovery: status=%s turn=%+v", rejected.Status, sp.routerTurn)
				}
				return
			}

			if err := sp.s.herdr.Call(t.Context(), "workspace.close", map[string]any{"workspace_id": "wOld"}, nil); err != nil {
				t.Fatal(err)
			}
			if scenario == "direct save failure" {
				if _, err := sp.db.Exec(`CREATE TRIGGER reject_turn_update BEFORE UPDATE ON kv
					WHEN NEW.k = 'router_turn' BEGIN SELECT RAISE(ABORT, 'fixture'); END`); err != nil {
					t.Fatal(err)
				}
				w2 := requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-b","confirm":true}`)
				if w2.Code != http.StatusInternalServerError || sp.st.Settings.RouterModel != "initial-model" ||
					f.count("agent.start") != 0 || sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 1 {
					t.Fatalf("direct launch save failure leaked state: %d %s model=%q started=%d turn=%+v",
						w2.Code, w2.Body, sp.st.Settings.RouterModel, f.count("agent.start"), sp.routerTurn)
				}
				return
			}

			w2 := requestTestRouterSwitchBody(sp, `{"kind":"claude","machine":"","model":"model-b","confirm":true}`)
			if w2.Code != http.StatusAccepted || sp.routerSwitch != nil || sp.st.Settings.RouterModel != "model-b" {
				t.Fatalf("direct launch after exit failed: %d %s switch=%+v model=%q", w2.Code, w2.Body, sp.routerSwitch, sp.st.Settings.RouterModel)
			}
			launchRouter(t, sp)
			if f.count("agent.start") != 1 {
				t.Fatalf("replacement did not start: %d", f.count("agent.start"))
			}
			if scenario == "rejected with unsettled triggers" {
				if sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 0 || !slices.Equal(sp.routerTurn.Triggers, []string{delivered.ID}) {
					t.Fatalf("direct launch did not preserve triggers while clearing backoff: %+v", sp.routerTurn)
				}
				sp.tick(t.Context())
				if sp.routerTurn == nil || sp.routerTurn.Pane == pane ||
					len(f.panes[sp.routerTurn.Pane].said) == 0 || !strings.Contains(f.panes[sp.routerTurn.Pane].said[0], delivered.ID) {
					t.Fatalf("new Router did not immediately receive handoff: turn=%+v", sp.routerTurn)
				}
				if rejected.Status != "queued" {
					t.Fatalf("rejected trigger should stay queued until handoff settles: %s", rejected.Status)
				}
				return
			}
			if sp.routerTurn != nil {
				t.Fatalf("direct launch left stale rejected turn: %+v", sp.routerTurn)
			}
			sp.tick(t.Context())
			if rejected.Status != "delivered" || sp.routerTurn == nil || sp.routerTurn.Pane == pane {
				t.Fatalf("queued rejected message did not deliver immediately after direct launch: status=%s turn=%+v", rejected.Status, sp.routerTurn)
			}
		})
	}
}

func TestRouterSwitchIdenticalCrossMachineRetryAcrossSourceOutage(t *testing.T) {
	isolateHistory(t)

	for _, scenario := range []string{"source misses retry", "source answers on retry", "source stays offline migrates off", "source recovers with changed session cancels"} {
		t.Run(scenario, func(t *testing.T) {
			remote, _, nodeDir := remoteRig(t)
			hubHerdr, sourceHerdr := newFakeHerdr(t), newFakeHerdr(t)
			sp := newRouterTestSuper(t, hubHerdr)
			sp.st.Settings.DreamAt = "off"
			node := remote.s.herdr.remote["mac"]
			node.conn = &herdrConn{dial: sourceHerdr.dial}
			sp.s.herdr.attach(node)
			sp.setRouterOn("mac", "")
			if err := sp.syncRouter(t.Context()); err != nil {
				t.Fatal(err)
			}
			rawPane := sourceHerdr.add("wOld", routerLabel, routerName, "claude", nodeDir)
			sourceHerdr.panes[rawPane].status = "working"
			sourceHerdr.panes[rawPane].log = "old-session.jsonl"
			wantPane := join(rawPane, "mac")

			unansweredDial := func(context.Context) (net.Conn, error) {
				return nil, errors.New("source herdr did not answer")
			}
			if scenario == "source answers on retry" {
				node.conn = &herdrConn{dial: unansweredDial}
			}

			const body = `{"kind":"claude","machine":"","model":"model-a","confirm":true}`
			w1 := requestTestRouterSwitchBody(sp, body)
			if w1.Code != http.StatusAccepted || sp.routerSwitch == nil {
				t.Fatalf("first request: %d %s", w1.Code, w1.Body)
			}
			first := sp.routerSwitch
			origAt := time.Now().Add(-(routerSwitchWait - time.Minute))
			first.requestedAt = origAt

			if scenario == "source answers on retry" {
				node.conn = &herdrConn{dial: sourceHerdr.dial}
			} else {
				node.conn = &herdrConn{dial: unansweredDial}
			}

			w2 := requestTestRouterSwitchBody(sp, body)
			if w2.Code != http.StatusAccepted || sp.routerSwitch != first || !sp.routerSwitch.requestedAt.Equal(origAt) {
				t.Fatalf("cross-machine retry reset reservation or deadline: code=%d body=%s samePtr=%t got=%+v origAt=%v",
					w2.Code, w2.Body, sp.routerSwitch == first, sp.routerSwitch, origAt)
			}
			if first.awaitSource || first.pane != wantPane || first.session != "old-session" {
				t.Fatalf("session identity not preserved/bound: %+v (want pane=%q)", first, wantPane)
			}
			if !strings.Contains(w2.Body.String(), `"handover":true`) {
				t.Fatalf("retry response lost handover flag: %s", w2.Body)
			}

			switch scenario {
			case "source stays offline migrates off":
				node.Since = time.Now().Add(-awayGrace - time.Second)
				sp.mu.Lock()
				sp.unanswered["mac"] = time.Now().Add(-awayGrace - time.Second)
				offline := sp.routerSourceOfflineLocked("mac")
				sp.mu.Unlock()
				if !offline {
					t.Fatal("expected source to be confirmed offline past awayGrace")
				}
				sp.tick(t.Context())
				launchRouter(t, sp)
				if sp.routerSwitch != nil || sp.handover != nil || sp.st.Settings.RouterMachine != "" ||
					sp.st.Settings.RouterModel != "model-a" || hubHerdr.count("agent.start") != 1 ||
					sourceHerdr.count("workspace.close") != 0 || sp.st.retiredRouters["mac"] == nil ||
					!strings.Contains(chatEvents(sp), "原电脑离线或未响应，已跳过原电脑的记忆交接与同步") {
					t.Fatalf("confirmed offline source did not migrate off: switch=%+v machine=%q model=%q started=%d closed=%d retired=%+v events=%s",
						sp.routerSwitch, sp.st.Settings.RouterMachine, sp.st.Settings.RouterModel,
						hubHerdr.count("agent.start"), sourceHerdr.count("workspace.close"), sp.st.retiredRouters, chatEvents(sp))
				}
			case "source recovers with changed session cancels":
				sourceHerdr.panes[rawPane].log = "replaced-session.jsonl"
				node.conn = &herdrConn{dial: sourceHerdr.dial}
				sp.tick(t.Context())
				if sp.routerSwitch != nil || sp.handover != nil || hubHerdr.count("agent.start") != 0 ||
					!strings.Contains(chatEvents(sp), "原会话或启动设置已变更，请重试") {
					t.Fatalf("recovered source with changed session did not cancel: switch=%+v started=%d events=%s",
						sp.routerSwitch, hubHerdr.count("agent.start"), chatEvents(sp))
				}
			default:
				sp.mu.Lock()
				sp.expireAgentSwitchLocked(origAt.Add(routerSwitchWait))
				sp.mu.Unlock()
				if sp.routerSwitch != nil || !strings.Contains(chatEvents(sp), "等待交接超时") {
					t.Fatalf("cross-machine retry did not expire at original deadline: switch=%+v events=%s", sp.routerSwitch, chatEvents(sp))
				}
			}
		})
	}
}
