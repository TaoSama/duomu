package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func promiseAPIRequest(t *testing.T, sp *Super, method, path string, body any, pane string) *httptest.ResponseRecorder {
	t.Helper()
	var encoded []byte
	var err error
	if body != nil {
		encoded, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	req.Header.Set("Authorization", "Bearer test-tok")
	req.Header.Set("Content-Type", "application/json")
	if pane != "" {
		req.Header.Set(watchPaneHeader, pane)
	}
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, req)
	return recorder
}

func promiseActiveTurn(sp *Super, pane string) {
	sp.routerTurn = &routerTurn{Pane: pane, StartedAt: time.Now().Add(-time.Minute), LastAt: time.Now().Add(-time.Minute)}
}

func TestPromiseActionTimerHTTPAndTurnProgress(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	const pane = "router:p1"
	promiseActiveTurn(sp, pane)
	res := promiseAPIRequest(t, sp, http.MethodPost, "/api/super/timers", map[string]any{
		"spec": "in 30m", "text": "检查发布", "thread": mainThread, "owner": routerName,
	}, pane)
	if res.Code != http.StatusOK {
		t.Fatalf("timer status = %d: %s", res.Code, res.Body)
	}
	if !slices.Contains(sp.routerTurn.PromiseActions, promiseActionTimer) {
		t.Fatalf("timer action not recorded: %+v", sp.routerTurn.PromiseActions)
	}
	scope := promiseActionScope{Pane: pane, StartedAt: sp.routerTurn.StartedAt, Valid: true}
	sp.recordPromiseAction(scope, promiseActionTimer)
	foreign := scope
	foreign.Pane = "router:other"
	sp.recordPromiseAction(foreign, promiseActionSpawn)
	if len(sp.routerTurn.PromiseActions) != 1 {
		t.Fatalf("duplicate or foreign actions recorded: %q", sp.routerTurn.PromiseActions)
	}
	sp.recordPromiseAction(scope, promiseActionSpawn)
	if !slices.Contains(sp.routerTurn.PromiseActions, promiseActionSpawn) {
		t.Fatalf("second action in the same turn was lost: %q", sp.routerTurn.PromiseActions)
	}
	_, persisted := readPersistedRouterTurn(t, sp)
	if !slices.Contains(persisted.PromiseActions, promiseActionTimer) || !slices.Contains(persisted.PromiseActions, promiseActionSpawn) {
		t.Fatalf("persisted actions = %q", persisted.PromiseActions)
	}

	next := &Trigger{ID: "next", Source: "chat", Deliveries: map[string]deliveryAttempt{
		routerName: {Pane: pane, At: time.Now()},
	}}
	progress := sp.deliveredRouterProgressLocked([]*Trigger{next})
	if progress == nil {
		t.Fatal("next delivery did not advance turn")
	}
	progress.publish(sp)
	if !slices.Contains(sp.routerTurn.PromiseActions, promiseActionTimer) {
		t.Fatalf("action lost across delivery batch: %q", sp.routerTurn.PromiseActions)
	}
}

func TestPromiseActionRejectedRequestsDoNotCount(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		body map[string]any
	}{
		{"invalid timer", "/api/super/timers", map[string]any{"spec": "not-a-time", "text": "检查"}},
		{"invalid spawn", "/api/super/spawn", map[string]any{"kind": "claude"}},
		{"missing task", "/api/super/task", map[string]any{"action": "progress", "path": "tasks/missing.md", "detail": "progress"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, _ := newPendingTestEnv(t)
			promiseActiveTurn(sp, "router:p1")
			res := promiseAPIRequest(t, sp, http.MethodPost, tc.path, tc.body, "router:p1")
			if res.Code < 400 {
				t.Fatalf("invalid request status = %d: %s", res.Code, res.Body)
			}
			if len(sp.routerTurn.PromiseActions) != 0 {
				t.Fatalf("failed request recorded actions: %q", sp.routerTurn.PromiseActions)
			}
		})
	}
}

func TestPromiseActionReplyAndTaskHTTP(t *testing.T) {
	t.Run("question card", func(t *testing.T) {
		sp, _, _ := newPendingTestEnv(t)
		promiseActiveTurn(sp, "router:p1")
		res := promiseAPIRequest(t, sp, http.MethodPost, "/api/super/reply", map[string]any{
			"thread": mainThread, "text": "请选择", "options": []string{"甲", "乙"},
		}, "router:p1")
		if res.Code != http.StatusOK || !slices.Contains(sp.routerTurn.PromiseActions, promiseActionAsk) {
			t.Fatalf("question response = %d %s, actions=%q", res.Code, res.Body, sp.routerTurn.PromiseActions)
		}
	})
	t.Run("ordinary reply", func(t *testing.T) {
		sp, _, _ := newPendingTestEnv(t)
		promiseActiveTurn(sp, "router:p1")
		res := promiseAPIRequest(t, sp, http.MethodPost, "/api/super/reply", map[string]any{
			"thread": mainThread, "text": "我会跟进",
		}, "router:p1")
		if res.Code != http.StatusOK || len(sp.routerTurn.PromiseActions) != 0 {
			t.Fatalf("ordinary reply = %d %s, actions=%q", res.Code, res.Body, sp.routerTurn.PromiseActions)
		}
	})
	t.Run("start task", func(t *testing.T) {
		sp, _, _ := newPendingTestEnv(t)
		promiseActiveTurn(sp, "router:p1")
		res := promiseAPIRequest(t, sp, http.MethodPost, "/api/super/task", map[string]any{
			"action": "start", "path": "tasks/follow.md",
		}, "router:p1")
		if res.Code != http.StatusOK || !slices.Contains(sp.routerTurn.PromiseActions, promiseActionTask) {
			t.Fatalf("start task = %d %s, actions=%q", res.Code, res.Body, sp.routerTurn.PromiseActions)
		}
	})
	t.Run("close task", func(t *testing.T) {
		sp, _, _ := newPendingTestEnv(t)
		if _, err := sp.updateTask(TaskUpdate{Action: "start", Path: "tasks/close.md"}); err != nil {
			t.Fatal(err)
		}
		promiseActiveTurn(sp, "router:p1")
		res := promiseAPIRequest(t, sp, http.MethodPost, "/api/super/task", map[string]any{
			"action": "close", "path": "tasks/close.md", "detail": "已完成", "outcome": "done",
		}, "router:p1")
		if res.Code != http.StatusOK || len(sp.routerTurn.PromiseActions) != 0 {
			t.Fatalf("close task = %d %s, actions=%q", res.Code, res.Body, sp.routerTurn.PromiseActions)
		}
	})
}

func TestPromiseActionSuccessfulSpawnHTTP(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.s.token = "test-tok"
	const pane = "router:p1"
	promiseActiveTurn(sp, pane)
	recorder := promiseAPIRequest(t, sp, http.MethodPost, "/api/super/spawn", map[string]any{
		"kind": "claude", "name": "follow-up", "cwd": t.TempDir(), "task": "跟进修复", "alias": "",
	}, pane)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("spawn status = %d: %s", recorder.Code, recorder.Body)
	}
	if !slices.Contains(sp.routerTurn.PromiseActions, promiseActionSpawn) {
		t.Fatalf("spawn action not recorded: %q", sp.routerTurn.PromiseActions)
	}
}

func TestPromiseActionScopeRemoteMachinePane(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	sp.s.auths = newAuth(db, "test-tok")
	sp.s.auths.devices[hashToken("node-token")] = &Device{ID: "node-1", Kind: "machine"}
	remotePane := join("router:p1", "node-1")
	promiseActiveTurn(sp, remotePane)
	req := httptest.NewRequest(http.MethodPost, "/api/super/timers", nil)
	req.Header.Set("Authorization", "Bearer node-token")
	req.Header.Set(watchPaneHeader, "router:p1")
	scope := sp.s.promiseActionScope(req)
	if !scope.Valid || scope.Pane != remotePane {
		t.Fatalf("remote scope = %+v, want pane %q", scope, remotePane)
	}
	sp.recordPromiseAction(scope, promiseActionTimer)
	if !slices.Contains(sp.routerTurn.PromiseActions, promiseActionTimer) {
		t.Fatalf("remote Router action not recorded: %q", sp.routerTurn.PromiseActions)
	}
}

func TestPromiseActionScopeRejectsLateResponse(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	const pane = "router:p1"
	promiseActiveTurn(sp, pane)
	oldScope := promiseActionScope{Pane: pane, StartedAt: sp.routerTurn.StartedAt, Valid: true}
	sp.routerTurn = &routerTurn{Pane: pane, StartedAt: oldScope.StartedAt.Add(time.Second), LastAt: oldScope.StartedAt.Add(time.Second)}
	sp.recordPromiseAction(oldScope, promiseActionSpawn)
	if len(sp.routerTurn.PromiseActions) != 0 {
		t.Fatalf("late response contaminated a newer turn: %q", sp.routerTurn.PromiseActions)
	}
	currentScope := promiseActionScope{Pane: pane, StartedAt: sp.routerTurn.StartedAt, Valid: true}
	sp.recordPromiseAction(currentScope, promiseActionSpawn)
	if !slices.Contains(sp.routerTurn.PromiseActions, promiseActionSpawn) {
		t.Fatal("current turn action was not recorded")
	}
}

func TestPromiseCheckSettingDefaultsOnAndPersists(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	if !promiseCheckEnabled(sp.st.Settings) {
		t.Fatal("promise check should default on")
	}
	disabled := false
	settings := sp.st.Settings
	settings.PromiseCheck = &disabled
	res := call(http.MethodPost, "/api/super/settings", map[string]any{"settings": settings})
	if res.Code != http.StatusOK {
		t.Fatalf("save disabled setting = %d: %s", res.Code, res.Body)
	}
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	stored, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if promiseCheckEnabled(stored.Settings) {
		t.Fatal("explicit disabled setting did not persist")
	}
	var fields map[string]any
	encoded, err := json.Marshal(sp.st.Settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "promise_check")
	res = call(http.MethodPost, "/api/super/settings", map[string]any{"settings": fields})
	if res.Code != http.StatusOK || promiseCheckEnabled(sp.st.Settings) {
		t.Fatalf("omitted setting reset disabled value: %d %s", res.Code, res.Body)
	}
}

func TestPromiseRouterSettledQueuesReminderAfterRetryRecovery(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("promise-retry", routerLabel, routerName, "claude", sp.routerDir())
	agent := f.panes[pane]
	agent.sim = true
	var captured *promiseTurn
	sp.promiseCheckFn = func(turn *promiseTurn) {
		captured = turn
		sp.checkPromise(turn, sp.ingestDurableLocked)
	}
	if _, _, err := sp.sayLocked("检查这项任务", "", "", ""); err != nil {
		t.Fatal(err)
	}
	sp.tick(t.Context())
	if sp.routerTurn == nil {
		t.Fatal("Router turn was not delivered")
	}

	agent.sim, agent.status, agent.screen = false, "idle", "429\n❯"
	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)
	if turn := sp.routerTurn; turn == nil || !turn.Failed || turn.RetryAt.IsZero() {
		t.Fatalf("429 did not leave a retryable failed turn: %+v", turn)
	}
	if captured != nil || len(promiseReminderTriggers(sp)) != 0 {
		t.Fatal("a failed turn produced a promise reminder")
	}

	ageRouterTurn(t, sp, true)
	agent.onPrompt = func(text string) {
		agent.screen = "429\n❯ " + text + "\n⏺ Recovered\n❯"
		agent.box = text
		agent.enter()
	}
	sp.routerSettled(t.Context(), pane)
	if turn := sp.routerTurn; turn == nil || !turn.Failed || turn.Retries != 1 || f.count("agent.prompt") != 2 {
		t.Fatalf("retry did not preserve the recovering turn: %+v, prompts=%d", turn, f.count("agent.prompt"))
	}
	agent.onPrompt = nil
	agent.status = "idle"
	ageRouterTurn(t, sp, false)
	if _, warning := sp.Reply(mainThread, "我会跟进", "", nil); warning != "" {
		t.Fatal(warning)
	}
	sp.routerSettled(t.Context(), pane)
	if sp.routerTurn != nil {
		t.Fatal("recovered Router turn did not settle")
	}
	if captured == nil || captured.Reply != "我会跟进" {
		t.Fatalf("recovered turn snapshot = %+v", captured)
	}
	if got := len(promiseReminderTriggers(sp)); got != 1 {
		t.Fatalf("recovered turn queued %d reminders, want 1", got)
	}
}

func TestPromiseRouterSettledQueuesReminder(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("promise", routerLabel, routerName, "claude", sp.routerDir())
	agent := f.panes[pane]
	agent.sim = true
	if _, _, err := sp.sayLocked("检查这项任务", "", "", ""); err != nil {
		t.Fatal(err)
	}
	sp.tick(t.Context())
	if sp.routerTurn == nil {
		t.Fatal("Router turn was not delivered")
	}
	if _, warning := sp.Reply(mainThread, "我会跟进", "", nil); warning != "" {
		t.Fatal(warning)
	}
	var captured *promiseTurn
	sp.promiseCheckFn = func(turn *promiseTurn) {
		captured = turn
		sp.checkPromise(turn, sp.ingestDurableLocked)
	}
	agent.sim, agent.status = false, "idle"
	agent.screen = agent.simScreen()
	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)
	if sp.routerTurn != nil {
		t.Fatal("clean Router turn did not settle")
	}
	if captured == nil || captured.Reply != "我会跟进" {
		t.Fatalf("captured turn = %+v", captured)
	}
	if got := len(promiseReminderTriggers(sp)); got != 1 {
		t.Fatalf("routerSettled queued %d reminders, want 1", got)
	}
}
