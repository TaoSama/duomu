package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTaskDecisionDeferredProjectionAndAPI(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	sp.ensureMemory()
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	indexPath := filepath.Join(sp.memDir(), taskIndexPath)
	readIndex := func() string {
		t.Helper()
		b, err := os.ReadFile(indexPath)
		must(t, err)
		return string(b)
	}
	fetchTaskList := func() (TaskFollowup, map[string]any) {
		t.Helper()
		rec := call(http.MethodGet, "/api/super/task", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/super/task = %d: %s", rec.Code, rec.Body)
		}
		var typed struct {
			Tasks map[string]TaskFollowup `json:"tasks"`
		}
		must(t, json.Unmarshal(rec.Body.Bytes(), &typed))
		var raw struct {
			Tasks map[string]map[string]any `json:"tasks"`
		}
		must(t, json.Unmarshal(rec.Body.Bytes(), &raw))
		return typed.Tasks[followupTestPath], raw.Tasks[followupTestPath]
	}

	card, _ := sp.Reply(mainThread, "Confirm semantic index rollout plan", "", []string{"Proceed", "Hold"})
	changeTask(t, sp, now, TaskUpdate{Action: "start"})
	waitTask := changeTask(t, sp, now, TaskUpdate{Action: "wait", Decision: card.ID, Detail: "Waiting for rollout confirmation"})

	// 1. Ordinary waiting task: decision_deferred is false/omitted, next_at is set.
	if waitTask.Status != "waiting" || !waitTask.Waiting || waitTask.Decision != card.ID || waitTask.DecisionDeferred || waitTask.NextAt.IsZero() {
		t.Fatalf("ordinary waiting task view = %+v", waitTask)
	}
	listed, raw := fetchTaskList()
	if listed.Status != "waiting" || !listed.Waiting || listed.Decision != card.ID || listed.DecisionDeferred || listed.NextAt.IsZero() {
		t.Fatalf("ordinary waiting task list = %+v", listed)
	}
	if _, exists := raw["decision_deferred"]; exists {
		t.Fatalf("ordinary waiting JSON leaked decision_deferred: %v", raw)
	}
	if _, exists := raw["next_at"]; !exists {
		t.Fatalf("ordinary waiting JSON missing next_at: %v", raw)
	}
	idxBody := readIndex()
	if !strings.Contains(idxBody, `"`+followupTestPath+`" · waiting · decision #`+card.ID+` · next check `) ||
		strings.Contains(idxBody, "decision deferred") {
		t.Fatalf("ordinary waiting index = %q", idxBody)
	}

	// 2. Pin & mute (deferred): decision_deferred is true, next_at is omitted, index updates immediately.
	deferRequest(t, call, card.ID, true, http.StatusOK)
	sp.mu.Lock()
	deferredView := sp.taskViewLocked(sp.st.TaskFollowups[followupTestPath], now)
	sp.mu.Unlock()
	if deferredView.Status != "waiting" || !deferredView.Waiting || deferredView.Decision != card.ID || !deferredView.DecisionDeferred || !deferredView.NextAt.IsZero() {
		t.Fatalf("deferred task view = %+v", deferredView)
	}
	listed, raw = fetchTaskList()
	if listed.Status != "waiting" || !listed.Waiting || listed.Decision != card.ID || !listed.DecisionDeferred || !listed.NextAt.IsZero() {
		t.Fatalf("deferred task list = %+v", listed)
	}
	if got, ok := raw["decision_deferred"].(bool); !ok || !got {
		t.Fatalf("deferred JSON missing decision_deferred=true: %v", raw)
	}
	if _, exists := raw["next_at"]; exists {
		t.Fatalf("deferred JSON should omit next_at: %v", raw)
	}
	idxBody = readIndex()
	if !strings.Contains(idxBody, `"`+followupTestPath+`" · waiting · decision #`+card.ID+` · decision deferred (muted)`) ||
		strings.Contains(idxBody, "· next check ") {
		t.Fatalf("deferred index = %q", idxBody)
	}

	// 3a. Unpin / restore reminder: decision_deferred disappears and next_at returns.
	deferRequest(t, call, card.ID, false, http.StatusOK)
	listed, raw = fetchTaskList()
	if listed.Status != "waiting" || !listed.Waiting || listed.Decision != card.ID || listed.DecisionDeferred || listed.NextAt.IsZero() {
		t.Fatalf("restored task list = %+v", listed)
	}
	if _, exists := raw["decision_deferred"]; exists {
		t.Fatalf("restored JSON still has decision_deferred: %v", raw)
	}
	if _, exists := raw["next_at"]; !exists {
		t.Fatalf("restored JSON missing next_at: %v", raw)
	}
	idxBody = readIndex()
	if strings.Contains(idxBody, "decision deferred") ||
		!strings.Contains(idxBody, `"`+followupTestPath+`" · waiting · decision #`+card.ID+` · next check `) {
		t.Fatalf("restored index = %q", idxBody)
	}

	// 3b. Re-defer then resolve: decision_deferred is cleared in view, API JSON, and tasks/index.md.
	deferRequest(t, call, card.ID, true, http.StatusOK)
	resolved := changeTask(t, sp, now, TaskUpdate{Action: "resolve", Detail: "User confirmed rollout"})
	if resolved.Status != "active" || resolved.Waiting || resolved.Decision != "" || resolved.DecisionDeferred {
		t.Fatalf("resolved task view = %+v", resolved)
	}
	listed, raw = fetchTaskList()
	if listed.Status != "active" || listed.Waiting || listed.Decision != "" || listed.DecisionDeferred {
		t.Fatalf("resolved task list = %+v", listed)
	}
	if _, exists := raw["decision_deferred"]; exists {
		t.Fatalf("resolved JSON still has decision_deferred: %v", raw)
	}
	idxBody = readIndex()
	if strings.Contains(idxBody, "decision deferred") || strings.Contains(idxBody, "decision #"+card.ID) ||
		!strings.Contains(idxBody, `"`+followupTestPath+`" · active · next check `) {
		t.Fatalf("resolved index = %q", idxBody)
	}
}

func TestTaskDecisionDeferredEdgeCasesAndCompat(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	now := time.Now()

	// Empty decision must never be marked deferred even if Deferred has stray/other IDs.
	sp.mu.Lock()
	sp.st.Deferred = []string{"", "e99999"}
	noDecision := &TaskFollowup{Path: followupTestPath, Waiting: true, Decision: "", DecisionDeferred: true}
	view := sp.taskViewLocked(noDecision, now)
	sp.mu.Unlock()
	if view.DecisionDeferred || view.Decision != "" {
		t.Fatalf("waiting task without decision = %+v", view)
	}

	// Closed task must never report decision_deferred even if its prior decision ID is deferred.
	sp.mu.Lock()
	closed := &TaskFollowup{Path: followupTestPath, Waiting: true, Decision: "e99999", DecisionDeferred: true, ClosedAt: now}
	closedView := sp.taskViewLocked(closed, now)
	sp.mu.Unlock()
	if closedView.Status != "closed" || closedView.DecisionDeferred || closedView.Decision != "" {
		t.Fatalf("closed task view = %+v", closedView)
	}

	// saveTaskLocked strips the view-only DecisionDeferred field before persisting to SQLite.
	sp.mu.Lock()
	toSave := &TaskFollowup{Path: followupTestPath, Waiting: true, Decision: "e99999", DecisionDeferred: true, Version: 1}
	must(t, sp.saveTaskLocked(toSave, nil, nil, nil))
	sp.mu.Unlock()
	var persistedJSON string
	must(t, db.QueryRow(`SELECT data FROM task_followups WHERE path = ?`, followupTestPath).Scan(&persistedJSON))
	if strings.Contains(persistedJSON, "decision_deferred") {
		t.Fatalf("persisted task record leaked decision_deferred: %s", persistedJSON)
	}
	if toSave.DecisionDeferred {
		t.Fatal("saveTaskLocked left DecisionDeferred=true on stored task")
	}

	// Deserialization compatibility: legacy JSON without decision_deferred and view JSON with it.
	var legacy TaskFollowup
	must(t, json.Unmarshal([]byte(`{"path":"tasks/legacy.md","waiting":true,"decision":"e100","status":"waiting"}`), &legacy))
	if legacy.DecisionDeferred || legacy.Decision != "e100" || !legacy.Waiting {
		t.Fatalf("legacy unmarshal = %+v", legacy)
	}
	var withFlag TaskFollowup
	must(t, json.Unmarshal([]byte(`{"path":"tasks/muted.md","waiting":true,"decision":"e200","decision_deferred":true,"status":"waiting"}`), &withFlag))
	if !withFlag.DecisionDeferred || withFlag.Decision != "e200" {
		t.Fatalf("view unmarshal = %+v", withFlag)
	}
}

func TestTaskDecisionDeferredDirectCardSettlementRefreshesAndSyncsIndex(t *testing.T) {
	cases := []struct {
		name   string
		check  bool
		settle func(t *testing.T, call pendingRequest, cardID string)
	}{
		{
			name: "say_pick_option",
			settle: func(t *testing.T, call pendingRequest, cardID string) {
				rec := call(http.MethodPost, "/api/super/say", map[string]any{"re": cardID, "text": "Proceed", "pick": true})
				if rec.Code != http.StatusOK {
					t.Fatalf("POST /api/super/say = %d: %s", rec.Code, rec.Body)
				}
			},
		},
		{
			name: "decide_pick_option",
			settle: func(t *testing.T, call pendingRequest, cardID string) {
				rec := call(http.MethodPost, "/api/super/decide", map[string]any{"id": cardID, "choice": "Proceed"})
				if rec.Code != http.StatusOK {
					t.Fatalf("POST /api/super/decide (option) = %d: %s", rec.Code, rec.Body)
				}
			},
		},
		{
			name:  "dismiss_check",
			check: true,
			settle: func(t *testing.T, call pendingRequest, cardID string) {
				rec := call(http.MethodPost, "/api/super/dismiss", map[string]any{"id": cardID})
				if rec.Code != http.StatusOK {
					t.Fatalf("POST /api/super/dismiss = %d: %s", rec.Code, rec.Body)
				}
			},
		},
		{
			name:  "decide_confirm_check",
			check: true,
			settle: func(t *testing.T, call pendingRequest, cardID string) {
				rec := call(http.MethodPost, "/api/super/decide", map[string]any{"id": cardID})
				if rec.Code != http.StatusOK {
					t.Fatalf("POST /api/super/decide (check) = %d: %s", rec.Code, rec.Body)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			sp.ensureMemory()
			now := time.Now()
			sp.nowFn = func() time.Time { return now }

			// Wire a fake remote router node so triggerRouterSync pushes memory/tasks/index.md.
			nodeHome := t.TempDir()
			t.Setenv("DUOMU_HOME", nodeHome)
			nodeDir := filepath.Join(nodeHome, "router")
			t.Cleanup(func() { stopRouterDeletionWatch(nodeDir) })
			must(t, os.MkdirAll(filepath.Join(nodeDir, "memory", "tasks"), 0o700))
			node := &Server{node: true}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/router/files", node.getRouterFiles)
			mux.HandleFunc("POST /api/router/files", node.putRouterFiles)
			ts := httptest.NewServer(mux)
			t.Cleanup(ts.Close)

			target, err := url.Parse(ts.URL)
			must(t, err)
			client := &http.Client{Transport: rewriteHost{target.Host}}
			sp.s.herdr = &Herdr{local: &Machine{Local: true}, remote: map[string]*Machine{
				"mac": {ID: "mac", Name: "mac", Online: true, client: client},
			}}
			sp.mu.Lock()
			sp.st.Settings.RouterMachine = "mac"
			sp.mu.Unlock()
			sp.setRouterOn("mac", "")
			sp.rsync.machine = "mac"
			sp.rsync.minGap = 10 * time.Millisecond
			t.Cleanup(func() {
				sp.rsync.mu.Lock()
				sp.rsync.stopTimerLocked()
				sp.rsync.mu.Unlock()
				sp.rsync.run.Lock()
				sp.rsync.run.Unlock()
			})

			var card *Entry
			if tc.check {
				sp.mu.Lock()
				card = sp.addEntryReplyLocked("collie", mainThread, "Please check rollout notes", "", "", nil, nil, true)
				sp.mu.Unlock()
			} else {
				card, _ = sp.Reply(mainThread, "Confirm rollout plan", "", []string{"Proceed", "Hold"})
			}
			changeTask(t, sp, now, TaskUpdate{Action: "start"})
			changeTask(t, sp, now, TaskUpdate{Action: "wait", Decision: card.ID, Detail: "Waiting for decision"})
			deferRequest(t, call, card.ID, true, http.StatusOK)

			waitRemoteIndex := func(wantSub, rejectSub string) {
				t.Helper()
				remotePath := filepath.Join(nodeDir, routerTaskIndexPath)
				deadline := time.Now().Add(3 * time.Second)
				var last string
				for time.Now().Before(deadline) {
					if b, err := os.ReadFile(remotePath); err == nil {
						last = string(b)
						if (wantSub == "" || strings.Contains(last, wantSub)) &&
							(rejectSub == "" || !strings.Contains(last, rejectSub)) {
							return
						}
					}
					time.Sleep(15 * time.Millisecond)
				}
				t.Fatalf("remote %s did not sync (want %q, reject %q): %q", routerTaskIndexPath, wantSub, rejectSub, last)
			}

			// Confirm the deferred marker synced to the remote router first.
			waitRemoteIndex("decision deferred (muted)", "")
			// Wait for the defer sync to settle so the settlement triggers a fresh sync.
			sp.rsync.run.Lock()
			sp.rsync.run.Unlock()

			// Settle the card directly without calling duomu task resolve.
			tc.settle(t, call, card.ID)

			// 1. GET /api/super/task omits decision_deferred immediately.
			rec := call(http.MethodGet, "/api/super/task", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/super/task = %d: %s", rec.Code, rec.Body)
			}
			var raw struct {
				Tasks map[string]map[string]any `json:"tasks"`
			}
			must(t, json.Unmarshal(rec.Body.Bytes(), &raw))
			if _, exists := raw.Tasks[followupTestPath]["decision_deferred"]; exists {
				t.Fatalf("settled task JSON still has decision_deferred: %v", raw.Tasks[followupTestPath])
			}

			// 2. Local tasks/index.md refreshes immediately without waiting for the 1-minute tick.
			localBody, err := os.ReadFile(filepath.Join(sp.memDir(), taskIndexPath))
			must(t, err)
			if strings.Contains(string(localBody), "decision deferred") || strings.Contains(string(localBody), "decision #"+card.ID) {
				t.Fatalf("local tasks/index.md still stale after direct settlement: %q", string(localBody))
			}

			// 3. Remote router receives the refreshed tasks/index.md without decision deferred.
			waitRemoteIndex(`"`+followupTestPath+`" · waiting`, "decision deferred")
		})
	}
}

func setupDeferredTaskRemoteSync(t *testing.T, sp *Super) func(wantSub, rejectSub string) {
	t.Helper()
	nodeHome := t.TempDir()
	t.Setenv("DUOMU_HOME", nodeHome)
	nodeDir := filepath.Join(nodeHome, "router")
	t.Cleanup(func() { stopRouterDeletionWatch(nodeDir) })
	must(t, os.MkdirAll(filepath.Join(nodeDir, "memory", "tasks"), 0o700))
	node := &Server{node: true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/router/files", node.getRouterFiles)
	mux.HandleFunc("POST /api/router/files", node.putRouterFiles)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	target, err := url.Parse(ts.URL)
	must(t, err)
	client := &http.Client{Transport: rewriteHost{target.Host}}
	sp.s.herdr = &Herdr{local: &Machine{Local: true}, remote: map[string]*Machine{
		"mac": {ID: "mac", Name: "mac", Online: true, client: client},
	}}
	sp.mu.Lock()
	sp.st.Settings.RouterMachine = "mac"
	sp.mu.Unlock()
	sp.setRouterOn("mac", "")
	sp.rsync.machine = "mac"
	sp.rsync.minGap = 10 * time.Millisecond
	t.Cleanup(func() {
		sp.rsync.mu.Lock()
		sp.rsync.stopTimerLocked()
		sp.rsync.mu.Unlock()
		sp.rsync.run.Lock()
		sp.rsync.run.Unlock()
	})
	return func(wantSub, rejectSub string) {
		t.Helper()
		remotePath := filepath.Join(nodeDir, routerTaskIndexPath)
		deadline := time.Now().Add(3 * time.Second)
		var last string
		for time.Now().Before(deadline) {
			if b, err := os.ReadFile(remotePath); err == nil {
				last = string(b)
				if (wantSub == "" || strings.Contains(last, wantSub)) &&
					(rejectSub == "" || !strings.Contains(last, rejectSub)) {
					return
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("remote %s did not sync (want %q, reject %q): %q", routerTaskIndexPath, wantSub, rejectSub, last)
	}
}

func TestTaskDecisionDeferredLeaderCardSettlementRefreshesAndSyncsIndex(t *testing.T) {
	cases := []struct {
		name   string
		settle func(t *testing.T, call pendingRequest, runID, cardID string)
	}{
		{
			name: "leader_say",
			settle: func(t *testing.T, call pendingRequest, _, cardID string) {
				rec := call(http.MethodPost, "/api/super/say", map[string]any{"re": cardID, "text": leaderProceed})
				if rec.Code != http.StatusOK {
					t.Fatalf("POST /api/super/say (leader) = %d: %s", rec.Code, rec.Body)
				}
			},
		},
		{
			name: "leader_decide",
			settle: func(t *testing.T, call pendingRequest, _, cardID string) {
				rec := call(http.MethodPost, "/api/super/decide", map[string]any{"id": cardID, "choice": leaderProceed})
				if rec.Code != http.StatusOK {
					t.Fatalf("POST /api/super/decide (leader) = %d: %s", rec.Code, rec.Body)
				}
			},
		},
		{
			name: "leader_stop",
			settle: func(t *testing.T, call pendingRequest, runID, _ string) {
				rec := call(http.MethodPost, "/api/super/leaders/"+runID+"/stop", nil)
				if rec.Code != http.StatusAccepted {
					t.Fatalf("POST /api/super/leaders/%s/stop = %d: %s", runID, rec.Code, rec.Body)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			sp.ensureMemory()
			now := time.Now()
			sp.nowFn = func() time.Time { return now }
			waitRemoteIndex := setupDeferredTaskRemoteSync(t, sp)

			run := leaderRun{
				ID:        "ldr-1",
				RootID:    "ldr-1",
				Role:      "leader",
				Name:      "leader-1",
				Title:     "Rollout leader",
				Primitive: "/goal",
				State:     "running",
				Created:   now,
				Deadline:  now.Add(leaderReviewWindow),
			}
			sp.mu.Lock()
			if sp.leaders.runs == nil {
				sp.leaders.runs = map[string]leaderRun{}
			}
			must(t, sp.newLeaderDecisionLocked(run, nil, "blocked", "Confirm leader rollout?", leaderProceed))
			cardID := sp.leaders.runs[run.ID].Decision
			sp.mu.Unlock()
			if cardID == "" {
				t.Fatal("leader decision card ID not created")
			}

			changeTask(t, sp, now, TaskUpdate{Action: "start"})
			changeTask(t, sp, now, TaskUpdate{Action: "wait", Decision: cardID, Detail: "Waiting for leader confirmation"})
			deferRequest(t, call, cardID, true, http.StatusOK)

			waitRemoteIndex("decision deferred (muted)", "")
			sp.rsync.run.Lock()
			sp.rsync.run.Unlock()

			tc.settle(t, call, run.ID, cardID)

			rec := call(http.MethodGet, "/api/super/task", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/super/task = %d: %s", rec.Code, rec.Body)
			}
			var raw struct {
				Tasks map[string]map[string]any `json:"tasks"`
			}
			must(t, json.Unmarshal(rec.Body.Bytes(), &raw))
			if _, exists := raw.Tasks[followupTestPath]["decision_deferred"]; exists {
				t.Fatalf("settled leader task JSON still has decision_deferred: %v", raw.Tasks[followupTestPath])
			}

			localBody, err := os.ReadFile(filepath.Join(sp.memDir(), taskIndexPath))
			must(t, err)
			if strings.Contains(string(localBody), "decision deferred") || strings.Contains(string(localBody), "decision #"+cardID) {
				t.Fatalf("local tasks/index.md still stale after leader settlement: %q", string(localBody))
			}

			waitRemoteIndex(`"`+followupTestPath+`" · waiting`, "decision deferred")
		})
	}
}

func TestTaskDecisionDeferredThreadDeleteRefreshesAndSyncsIndex(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	sp.ensureMemory()
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	waitRemoteIndex := setupDeferredTaskRemoteSync(t, sp)

	const eventThread = "webhook:ci#42"
	card, _ := sp.Reply(eventThread, "Approve CI rerun?", "", []string{"Rerun", "Skip"})
	changeTask(t, sp, now, TaskUpdate{Action: "start"})
	changeTask(t, sp, now, TaskUpdate{Action: "wait", Decision: card.ID, Detail: "Waiting on CI event thread"})
	deferRequest(t, call, card.ID, true, http.StatusOK)

	waitRemoteIndex("decision deferred (muted)", "")
	sp.rsync.run.Lock()
	sp.rsync.run.Unlock()

	rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: []string{eventThread}})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s = %d: %s", threadDeletePath, rec.Code, rec.Body)
	}

	taskRec := call(http.MethodGet, "/api/super/task", nil)
	if taskRec.Code != http.StatusOK {
		t.Fatalf("GET /api/super/task = %d: %s", taskRec.Code, taskRec.Body)
	}
	var raw struct {
		Tasks map[string]map[string]any `json:"tasks"`
	}
	must(t, json.Unmarshal(taskRec.Body.Bytes(), &raw))
	if _, exists := raw.Tasks[followupTestPath]["decision_deferred"]; exists {
		t.Fatalf("task JSON after thread delete still has decision_deferred: %v", raw.Tasks[followupTestPath])
	}

	localBody, err := os.ReadFile(filepath.Join(sp.memDir(), taskIndexPath))
	must(t, err)
	if strings.Contains(string(localBody), "decision deferred") || strings.Contains(string(localBody), "decision #"+card.ID) {
		t.Fatalf("local tasks/index.md still stale after thread delete: %q", string(localBody))
	}

	waitRemoteIndex(`"`+followupTestPath+`" · waiting`, "decision deferred")
}
