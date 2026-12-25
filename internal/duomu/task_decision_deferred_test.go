package duomu

import (
	"encoding/json"
	"net/http"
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
