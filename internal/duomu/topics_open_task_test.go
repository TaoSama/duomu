package duomu

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// openTaskCard files a card under Build and an open task on it: bound to a
// worker that has ended, or waiting on the card.
func openTaskCard(t *testing.T, sp *Super, options []string, waiting bool) (*Entry, *TaskFollowup) {
	t.Helper()
	card, _, err := sp.reply(mainThread, "Confirm the plan first; final acceptance comes later", "", options, len(options) == 0, nil, nil, "", "", "Build")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	task := &TaskFollowup{Path: "tasks/build.md", CreatedAt: at, Version: 1}
	if waiting {
		task.Waiting, task.Decision = true, card.ID
	} else {
		w := &Worker{Name: "builder", Topic: "Build", Status: "gone", CreatedAt: at}
		w.markEnded(at.Add(time.Minute))
		sp.st.Workers[w.Name] = w
		task.Worker, task.WorkerCreated = w.Name, at
	}
	sp.st.TaskFollowups = map[string]*TaskFollowup{task.Path: task}
	return card, task
}

func wantTopic(t *testing.T, sp *Super, name, state string, doneAt time.Time) {
	t.Helper()
	if v := topicViewByName(sp, name); v.State != state || !v.DoneAt.Equal(doneAt) {
		t.Fatalf("topic %s = %q, done at %v, want %q, %v", name, v.State, v.DoneAt, state, doneAt)
	}
}

func TestTopicWithOpenTaskStaysOpenAfterDecision(t *testing.T) {
	for name, waiting := range map[string]bool{"worker": false, "card": true} {
		t.Run(name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			card, task := openTaskCard(t, sp, []string{"Go", "Wait"}, waiting)
			wantTopic(t, sp, "Build", topicPending, time.Time{})
			if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "Go", "re": card.ID, "pick": true}); rec.Code != http.StatusOK {
				t.Fatalf("say = %d: %s", rec.Code, rec.Body)
			}
			wantTopic(t, sp, "Build", topicDoing, time.Time{})

			closedAt := time.Now().Add(time.Minute)
			changeTask(t, sp, closedAt, TaskUpdate{Action: "close", Path: task.Path, Outcome: taskOutcomeDone, Detail: "accepted"})
			wantTopic(t, sp, "Build", topicDone, closedAt)
		})
	}
}

func TestTopicWithOpenTaskStaysOpenAfterCheckAck(t *testing.T) {
	for name, waiting := range map[string]bool{"worker": false, "card": true} {
		t.Run(name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			card, _ := openTaskCard(t, sp, nil, waiting)
			if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "An ordinary follow-up", "topic": "Build"}); rec.Code != http.StatusOK {
				t.Fatalf("say = %d: %s", rec.Code, rec.Body)
			}
			if !sp.st.Dismissed[card.ID] {
				t.Fatal("check is not seen")
			}
			wantTopic(t, sp, "Build", topicDoing, time.Time{})
		})
	}
}

// A choice the human dismissed sets its task aside, so the topic is finished
// unless another task in it is still open.
func TestTopicTaskWaitingOnDismissedChoice(t *testing.T) {
	now := time.Now()
	sp, _, _ := newPendingTestEnv(t)
	sp.nowFn = func() time.Time { return now }
	card, task := openTaskCard(t, sp, []string{"Go", "Wait"}, true)
	if err := sp.Dismiss(card.ID); err != nil {
		t.Fatal(err)
	}
	wantTopic(t, sp, "Build", topicDone, now)

	w := &Worker{Name: "other", Topic: "Build", Status: "gone", CreatedAt: task.CreatedAt}
	w.markEnded(now)
	sp.st.Workers[w.Name] = w
	sp.st.TaskFollowups["tasks/other.md"] = &TaskFollowup{Path: "tasks/other.md", CreatedAt: w.CreatedAt, Worker: w.Name, WorkerCreated: w.CreatedAt, Version: 1}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})
}

// Muting a choice sets its task aside as well. The card itself keeps its own
// topic open, so look at a task whose worker is in another topic.
func TestTopicTaskWaitingOnMutedChoice(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	card, task := openTaskCard(t, sp, []string{"Go", "Wait"}, false)
	if _, _, err := sp.reply(mainThread, "Working on it", "", nil, false, nil, nil, "", "", "Release"); err != nil {
		t.Fatal(err)
	}
	sp.st.Workers["builder"].Topic = "Release"
	task.Waiting, task.Decision = true, card.ID
	wantTopic(t, sp, "Release", topicDoing, time.Time{})
	if status, _, err := sp.setDeferredPending(card.ID, true); err != nil || status != http.StatusOK {
		t.Fatalf("mute = %d, %v", status, err)
	}
	wantTopic(t, sp, "Release", topicDone, sp.st.Workers["builder"].EndedAt)
}

func TestManualCloseWinsOverOpenTask(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	openTaskCard(t, sp, nil, false)
	sp.mu.Lock()
	_, err := sp.closeTopicLocked("Build")
	closedAt := sp.topicManualClosed["Build"].ClosedAt
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	wantTopic(t, sp, "Build", topicDone, closedAt)
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "One more thing", "topic": "Build"}); rec.Code != http.StatusOK {
		t.Fatalf("say = %d: %s", rec.Code, rec.Body)
	}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})
}

// A task belongs to one topic, its worker's before its card's, and follows
// that topic when it is renamed or merged into another.
func TestTaskTopicFollowsRenameAndMerge(t *testing.T) {
	for name, waiting := range map[string]bool{"worker": false, "card": true} {
		t.Run(name, func(t *testing.T) {
			sp := manualCloseTestSuper(t)
			_, task := openTaskCard(t, sp, nil, waiting)
			other, _, err := sp.reply(mainThread, "Another subject", "", nil, false, nil, nil, "", "", "Release")
			if err != nil {
				t.Fatal(err)
			}
			if !waiting {
				task.Decision = other.ID // settled earlier, in another topic
			}
			sp.flush()
			topic := func() string {
				sp.mu.Lock()
				defer sp.mu.Unlock()
				return sp.taskTopicLocked(task)
			}
			if got := topic(); got != "Build" {
				t.Fatalf("task topic = %q, want Build", got)
			}
			for _, move := range [][2]string{{"Build", "Renamed"}, {"Renamed", "Release"}} {
				if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: move[0], To: move[1]}); err != nil {
					t.Fatal(err)
				}
				if got := topic(); got != move[1] {
					t.Fatalf("after moving %s to %s the task topic = %q", move[0], move[1], got)
				}
				if v := topicViewByName(sp, move[0]); v.Name != "" {
					t.Fatalf("task kept the old topic: %+v", v)
				}
			}
		})
	}
}

// Resuming a worker gives its name a new record, which the task is not bound to.
func TestTopicWithOpenTaskFollowsResumedWorker(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	card, task := openTaskCard(t, sp, []string{"Go", "Wait"}, false)
	again := func(topic, resume string) *Worker {
		w := &Worker{Name: task.Worker, Topic: topic, Status: "gone", CreatedAt: task.WorkerCreated.Add(10 * time.Minute), Session: resume}
		w.setSession("session")
		w.markEnded(w.CreatedAt.Add(time.Minute))
		sp.st.Workers[w.Name] = w
		return w
	}
	again("Build", "session")
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "Go", "re": card.ID, "pick": true}); rec.Code != http.StatusOK {
		t.Fatalf("say = %d: %s", rec.Code, rec.Body)
	}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})

	closedAt := time.Now().Add(time.Minute)
	changeTask(t, sp, closedAt, TaskUpdate{Action: "close", Path: task.Path, Outcome: taskOutcomeDone, Detail: "accepted"})
	wantTopic(t, sp, "Build", topicDone, closedAt)

	// A fresh worker under the same name does other work.
	again("Release", "")
	if got := sp.taskTopicLocked(task); got != "" {
		t.Fatalf("task moved to %q with a fresh worker", got)
	}
}

// A task never brings back a topic that has left the list.
func TestOpenTaskDoesNotRestoreOldTopic(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	openTaskCard(t, sp, nil, false)
	sp.st.Entries = nil
	if v := topicViewByName(sp, "Build"); v.Name != "" {
		t.Fatalf("topic is back: %+v", v)
	}
}

// Re-binding an open task to a worker from another topic keeps the task's
// original topic in progress until the task closes, without counting the task
// under the new worker's topic.
func TestTopicWithOpenTaskStaysOpenAfterWorkerRebind(t *testing.T) {
	for _, startKind := range []string{"start-with-worker", "bind-on-review", "start-with-card"} {
		t.Run(startKind, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			base := time.Now().Add(-time.Hour).Truncate(time.Second)
			card, _, err := sp.reply(mainThread, "Initial work", "", []string{"Go", "Wait"}, false, nil, nil, "", "", "Build")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := sp.reply(mainThread, "Separate audit", "", nil, false, nil, nil, "", "", "Audit"); err != nil {
				t.Fatal(err)
			}
			w1 := &Worker{Name: "builder", Topic: "Build", Status: "working", CreatedAt: base}
			sp.st.Workers[w1.Name] = w1

			const taskPath = "tasks/rebind.md"
			switch startKind {
			case "start-with-worker":
				changeTask(t, sp, base, TaskUpdate{Action: "start", Path: taskPath, Worker: w1.Name})
			case "bind-on-review":
				changeTask(t, sp, base, TaskUpdate{Action: "start", Path: taskPath})
				changeTask(t, sp, base.Add(time.Minute), TaskUpdate{Action: "review", Path: taskPath, Worker: w1.Name, Detail: "bound"})
			case "start-with-card":
				changeTask(t, sp, base, TaskUpdate{Action: "start", Path: taskPath})
				changeTask(t, sp, base.Add(time.Minute), TaskUpdate{Action: "wait", Path: taskPath, Decision: card.ID})
			}
			if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "Go", "re": card.ID, "pick": true}); rec.Code != http.StatusOK {
				t.Fatalf("say = %d: %s", rec.Code, rec.Body)
			}
			if startKind == "start-with-card" {
				changeTask(t, sp, base.Add(2*time.Minute), TaskUpdate{Action: "resolve", Path: taskPath, Detail: "go"})
			}
			w1Ended := base.Add(5 * time.Minute)
			w1.Status = "gone"
			w1.markEnded(w1Ended)
			wantTopic(t, sp, "Build", topicDoing, time.Time{})

			// Re-bind to an active worker spawned under a different topic.
			w2 := &Worker{Name: "auditor", Topic: "Audit", Status: "working", CreatedAt: base.Add(10 * time.Minute)}
			sp.st.Workers[w2.Name] = w2
			changeTask(t, sp, base.Add(11*time.Minute), TaskUpdate{Action: "review", Path: taskPath, Worker: w2.Name, Detail: "checking"})

			wantTopic(t, sp, "Build", topicDoing, time.Time{})
			wantTopic(t, sp, "Audit", topicDoing, time.Time{})

			// Once the auditing worker ends, Audit completes while Build stays in progress.
			w2Ended := base.Add(15 * time.Minute)
			w2.Status = "gone"
			w2.markEnded(w2Ended)
			wantTopic(t, sp, "Build", topicDoing, time.Time{})
			wantTopic(t, sp, "Audit", topicDone, w2Ended)

			// Closing the task completes Build at closedAt without changing Audit.
			closedAt := base.Add(20 * time.Minute)
			changeTask(t, sp, closedAt, TaskUpdate{Action: "close", Path: taskPath, Outcome: taskOutcomeDone, Detail: "accepted"})
			wantTopic(t, sp, "Build", topicDone, closedAt)
			wantTopic(t, sp, "Audit", topicDone, w2Ended)
		})
	}
}

// Existing tasks saved without a stored topic keep working without a migration
// and lock in their original topic when re-bound to a worker in another topic.
func TestLegacyTaskWithoutStoredTopicKeepsOriginalTopicOnRebind(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	if _, _, err := sp.reply(mainThread, "Legacy build", "", nil, false, nil, nil, "", "", "Build"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.reply(mainThread, "Separate audit", "", nil, false, nil, nil, "", "", "Audit"); err != nil {
		t.Fatal(err)
	}
	w1 := &Worker{Name: "builder", Topic: "Build", Status: "gone", CreatedAt: base}
	w1.markEnded(base.Add(5 * time.Minute))
	sp.st.Workers[w1.Name] = w1

	const taskPath = "tasks/legacy.md"
	legacy := &TaskFollowup{Path: taskPath, CreatedAt: base, Worker: w1.Name, WorkerCreated: w1.CreatedAt, Version: 1}
	sp.st.TaskFollowups = map[string]*TaskFollowup{taskPath: legacy}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})

	w2 := &Worker{Name: "auditor", Topic: "Audit", Status: "working", CreatedAt: base.Add(10 * time.Minute)}
	sp.st.Workers[w2.Name] = w2
	changeTask(t, sp, base.Add(11*time.Minute), TaskUpdate{Action: "review", Path: taskPath, Worker: w2.Name, Detail: "rebound"})

	w2Ended := base.Add(15 * time.Minute)
	w2.Status = "gone"
	w2.markEnded(w2Ended)
	wantTopic(t, sp, "Build", topicDoing, time.Time{})
	wantTopic(t, sp, "Audit", topicDone, w2Ended)

	if got := reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, taskPath); got != "Build" {
		t.Fatalf("persisted legacy task topic = %q, want Build", got)
	}

	closedAt := base.Add(20 * time.Minute)
	changeTask(t, sp, closedAt, TaskUpdate{Action: "close", Path: taskPath, Outcome: taskOutcomeDone, Detail: "done"})
	wantTopic(t, sp, "Build", topicDone, closedAt)
	wantTopic(t, sp, "Audit", topicDone, w2Ended)
}

// Explicit topic renames/merges and targeted topic set updates move a task's
// stored topic when appropriate, while leaving rebound tasks anchored to their
// own topic when the helper worker's topic moves.
func TestReboundTaskFollowsExplicitTopicChange(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	if _, _, err := sp.reply(mainThread, "Build note", "", nil, false, nil, nil, "", "", "Build"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.reply(mainThread, "Audit note", "", nil, false, nil, nil, "", "", "Audit"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.reply(mainThread, "Release note", "", nil, false, nil, nil, "", "", "Release"); err != nil {
		t.Fatal(err)
	}
	w1 := &Worker{Name: "builder", Topic: "Build", Status: "working", CreatedAt: base}
	w2 := &Worker{Name: "auditor", Topic: "Audit", Status: "working", CreatedAt: base.Add(time.Minute)}
	sp.st.Workers[w1.Name] = w1
	sp.st.Workers[w2.Name] = w2

	const reboundPath = "tasks/rebound.md"
	changeTask(t, sp, base, TaskUpdate{Action: "start", Path: reboundPath, Worker: w1.Name})
	w1.Status = "gone"
	w1.markEnded(base.Add(2 * time.Minute))
	changeTask(t, sp, base.Add(3*time.Minute), TaskUpdate{Action: "review", Path: reboundPath, Worker: w2.Name, Detail: "rebound"})
	w2.Status = "gone"
	w2.markEnded(base.Add(4 * time.Minute))
	sp.flush()

	// Moving Audit (either via mv or set --worker) must not move the Build task.
	if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: "Audit", To: "AuditRenamed"}); err != nil {
		t.Fatal(err)
	}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})
	wantTopic(t, sp, "AuditRenamed", topicDone, w2.EndedAt)
	if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{To: "AuditFinal", Workers: []string{w2.Name}}); err != nil {
		t.Fatal(err)
	}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})

	// Renaming and merging Build moves the task along with Build.
	for _, move := range [][2]string{{"Build", "Renamed"}, {"Renamed", "Release"}} {
		if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: move[0], To: move[1]}); err != nil {
			t.Fatal(err)
		}
		if v := topicViewByName(sp, move[0]); v.Name != "" {
			t.Fatalf("old topic %s still present: %+v", move[0], v)
		}
		wantTopic(t, sp, move[1], topicDoing, time.Time{})
	}
	if got := reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, reboundPath); got != "Release" {
		t.Fatalf("persisted rebound task topic = %q, want Release", got)
	}

	// Explicit topic set on a task's matching worker or card updates the task's topic too.
	w3 := &Worker{Name: "mover", Topic: "Alpha", Status: "working", CreatedAt: base.Add(5 * time.Minute)}
	sp.st.Workers[w3.Name] = w3
	if _, _, err := sp.reply(mainThread, "Alpha note", "", nil, false, nil, nil, "", "", "Alpha"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.reply(mainThread, "Beta note", "", nil, false, nil, nil, "", "", "Beta"); err != nil {
		t.Fatal(err)
	}
	const workerTaskPath = "tasks/set-worker.md"
	changeTask(t, sp, base.Add(6*time.Minute), TaskUpdate{Action: "start", Path: workerTaskPath, Worker: w3.Name})
	w3.Status = "gone"
	w3.markEnded(base.Add(7 * time.Minute))

	card, _, err := sp.reply(mainThread, "Card note", "", []string{"Yes", "No"}, false, nil, nil, "", "", "Gamma")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.reply(mainThread, "Delta note", "", nil, false, nil, nil, "", "", "Delta"); err != nil {
		t.Fatal(err)
	}
	const cardTaskPath = "tasks/set-card.md"
	changeTask(t, sp, base.Add(6*time.Minute), TaskUpdate{Action: "start", Path: cardTaskPath})
	changeTask(t, sp, base.Add(7*time.Minute), TaskUpdate{Action: "wait", Path: cardTaskPath, Decision: card.ID})
	sp.flush()

	if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{To: "Beta", Workers: []string{w3.Name}}); err != nil {
		t.Fatal(err)
	}
	wantTopic(t, sp, "Alpha", topicDone, time.Time{})
	wantTopic(t, sp, "Beta", topicDoing, time.Time{})

	if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{To: "Delta", Entries: []string{card.ID}}); err != nil {
		t.Fatal(err)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, workerTaskPath); got != "Beta" {
		t.Fatalf("persisted worker task topic = %q, want Beta", got)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, cardTaskPath); got != "Delta" {
		t.Fatalf("persisted card task topic = %q, want Delta", got)
	}

	// Dry-run and failed organize transactions leave stored task topics untouched.
	preview, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: "Release", To: "DryTarget", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Tasks != 1 {
		t.Fatalf("dry-run preview tasks = %d, want 1", preview.Tasks)
	}
	if sp.st.TaskFollowups[reboundPath].Topic != "Release" ||
		reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, reboundPath) != "Release" {
		t.Fatalf("dry-run modified task topic: %+v", sp.st.TaskFollowups[reboundPath])
	}
	if _, err := sp.db.Exec(`CREATE TRIGGER fail_task_reorg_topic BEFORE INSERT ON search_docs
		WHEN NEW.doc_id='topic:rollbacktarget' BEGIN SELECT RAISE(ABORT, 'forced failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: "Release", To: "RollbackTarget"}); err == nil {
		t.Fatal("expected forced organize failure")
	}
	if sp.st.TaskFollowups[reboundPath].Topic != "Release" ||
		reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, reboundPath) != "Release" {
		t.Fatalf("failed organize mutated task topic: %+v", sp.st.TaskFollowups[reboundPath])
	}
}

// Re-binding a card-origin task to a worker in another topic must still let an
// explicit `topic set --entry` on the original card move the task with it.
func TestReboundCardTaskFollowsExplicitCardTopicSet(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	card, _, err := sp.reply(mainThread, "Confirm rollout", "", []string{"Go", "Wait"}, false, nil, nil, "", "", "Wrong")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.reply(mainThread, "Audit check", "", nil, false, nil, nil, "", "", "Audit"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.reply(mainThread, "Target topic", "", nil, false, nil, nil, "", "", "Correct"); err != nil {
		t.Fatal(err)
	}

	const taskPath = "tasks/card-rebind-set.md"
	changeTask(t, sp, base, TaskUpdate{Action: "start", Path: taskPath})
	changeTask(t, sp, base.Add(time.Minute), TaskUpdate{Action: "wait", Path: taskPath, Decision: card.ID})

	w2 := &Worker{Name: "auditor", Topic: "Audit", Status: "working", CreatedAt: base.Add(2 * time.Minute)}
	sp.st.Workers[w2.Name] = w2
	changeTask(t, sp, base.Add(3*time.Minute), TaskUpdate{Action: "review", Path: taskPath, Worker: w2.Name, Detail: "rebound"})
	w2Ended := base.Add(4 * time.Minute)
	w2.Status = "gone"
	w2.markEnded(w2Ended)
	sp.flush()

	res, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{To: "Correct", Entries: []string{card.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Tasks != 1 {
		t.Fatalf("organize tasks = %d, want 1", res.Tasks)
	}
	if v := topicViewByName(sp, "Wrong"); v.Name != "" {
		t.Fatalf("old topic Wrong still present: %+v", v)
	}
	if got := sp.st.TaskFollowups[taskPath].Topic; got != "Correct" {
		t.Fatalf("in-memory task topic = %q, want Correct", got)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, taskPath); got != "Correct" {
		t.Fatalf("persisted task topic = %q, want Correct", got)
	}
	changeTask(t, sp, base.Add(5*time.Minute), TaskUpdate{Action: "resolve", Path: taskPath, Detail: "go"})
	if err := sp.Dismiss(card.ID); err != nil {
		t.Fatal(err)
	}
	wantTopic(t, sp, "Correct", topicDoing, time.Time{})
	wantTopic(t, sp, "Audit", topicDone, w2Ended)

	closedAt := base.Add(10 * time.Minute)
	changeTask(t, sp, closedAt, TaskUpdate{Action: "close", Path: taskPath, Outcome: taskOutcomeDone, Detail: "done"})
	wantTopic(t, sp, "Correct", topicDone, closedAt)
	wantTopic(t, sp, "Audit", topicDone, w2Ended)
}

// Explicitly assigning a topic to an untagged worker via `topic set` must
// store that topic on its bound task so later same-name replacement and worker
// re-binding keep the task under the assigned topic.
func TestUntaggedWorkerTopicSetPersistsTaskTopicAcrossReplacementAndRebind(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	if _, _, err := sp.reply(mainThread, "Build work", "", nil, false, nil, nil, "", "", "Build"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.reply(mainThread, "Other work", "", nil, false, nil, nil, "", "", "Other"); err != nil {
		t.Fatal(err)
	}

	w1 := &Worker{Name: "worker-a", Topic: "", Status: "working", CreatedAt: base}
	sp.st.Workers[w1.Name] = w1

	const taskPath = "tasks/untagged-worker.md"
	changeTask(t, sp, base, TaskUpdate{Action: "start", Path: taskPath, Worker: w1.Name})
	w1Ended := base.Add(2 * time.Minute)
	w1.Status = "gone"
	w1.markEnded(w1Ended)
	sp.flush()

	preview, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{To: "Build", Workers: []string{w1.Name}, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Tasks != 1 {
		t.Fatalf("dry-run preview tasks = %d, want 1", preview.Tasks)
	}
	res, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{To: "Build", Workers: []string{w1.Name}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Tasks != 1 {
		t.Fatalf("organize tasks = %d, want 1", res.Tasks)
	}
	if got := sp.st.TaskFollowups[taskPath].Topic; got != "Build" {
		t.Fatalf("in-memory task topic after topic set = %q, want Build", got)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, taskPath); got != "Build" {
		t.Fatalf("persisted task topic after topic set = %q, want Build", got)
	}

	// Replace worker-a with a fresh same-name worker in Other, then re-bind to worker-b in Other.
	fresh := &Worker{Name: w1.Name, Topic: "Other", Status: "gone", CreatedAt: base.Add(5 * time.Minute)}
	fresh.setSession("fresh-session")
	fresh.markEnded(base.Add(6 * time.Minute))
	sp.st.Workers[fresh.Name] = fresh
	wantTopic(t, sp, "Build", topicDoing, time.Time{})
	wantTopic(t, sp, "Other", topicDone, fresh.EndedAt)

	w2 := &Worker{Name: "worker-b", Topic: "Other", Status: "working", CreatedAt: base.Add(7 * time.Minute)}
	sp.st.Workers[w2.Name] = w2
	changeTask(t, sp, base.Add(8*time.Minute), TaskUpdate{Action: "review", Path: taskPath, Worker: w2.Name, Detail: "rebound"})
	w2Ended := base.Add(9 * time.Minute)
	w2.Status = "gone"
	w2.markEnded(w2Ended)

	wantTopic(t, sp, "Build", topicDoing, time.Time{})
	wantTopic(t, sp, "Other", topicDone, w2Ended)
	if got := reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, taskPath); got != "Build" {
		t.Fatalf("persisted task topic after rebind = %q, want Build", got)
	}

	closedAt := base.Add(12 * time.Minute)
	changeTask(t, sp, closedAt, TaskUpdate{Action: "close", Path: taskPath, Outcome: taskOutcomeDone, Detail: "done"})
	wantTopic(t, sp, "Build", topicDone, closedAt)
	wantTopic(t, sp, "Other", topicDone, w2Ended)
}

// If an older hub rewrites a task_followups row without the topic field,
// reloading produces no error and falls back cleanly to the previous worker/card rule.
func TestTaskTopicDroppedByOldHubFallsBackCleanly(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	if _, _, err := sp.reply(mainThread, "Build work", "", nil, false, nil, nil, "", "", "Build"); err != nil {
		t.Fatal(err)
	}
	w1 := &Worker{Name: "builder", Topic: "Build", Status: "working", CreatedAt: base}
	sp.st.Workers[w1.Name] = w1

	const taskPath = "tasks/rollback.md"
	changeTask(t, sp, base, TaskUpdate{Action: "start", Path: taskPath, Worker: w1.Name})
	w1.Status = "gone"
	w1.markEnded(base.Add(2 * time.Minute))

	// Simulate an older hub rewriting the row without "topic".
	if _, err := sp.db.Exec(`UPDATE task_followups SET data = json_remove(data, '$.topic') WHERE path = ?`, taskPath); err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatalf("loadState after old-hub rewrite: %v", err)
	}
	sp.st.TaskFollowups = reloaded.TaskFollowups
	if got := sp.st.TaskFollowups[taskPath]; got == nil || got.Topic != "" {
		t.Fatalf("reloaded task = %+v, want empty stored topic", got)
	}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})
}

// On a single-connection SQLite pool, organizing topics with a legacy task
// whose decision card is cold (uncached) must read through the transaction's
// inventory instead of opening a second connection and self-deadlocking.
func TestTopicOrganizeColdTaskDecisionNoSingleConnDeadlock(t *testing.T) {
	sp := manualCloseTestSuper(t)
	sp.db.SetMaxOpenConns(1)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)

	card, _, err := sp.reply(mainThread, "Confirm legacy plan", "", []string{"Go", "Wait"}, false, nil, nil, "", "", "OldCard")
	if err != nil {
		t.Fatal(err)
	}
	plain, _, err := sp.reply(mainThread, "Plain note", "", nil, false, nil, nil, "", "", "OldCard")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := sp.reply(mainThread, "Unrelated topic", "", nil, false, nil, nil, "", "", "Other")
	if err != nil {
		t.Fatal(err)
	}
	sp.flush()

	// Evict card and plain from memory and caches so they are cold DB-only rows.
	sp.mu.Lock()
	sp.st.Entries = []*Entry{other}
	sp.heldCache = nil
	const coldTaskPath = "tasks/cold-card.md"
	const nonAskTaskPath = "tasks/cold-non-ask.md"
	coldTask := &TaskFollowup{Path: coldTaskPath, CreatedAt: base, Waiting: true, Decision: card.ID, Version: 1}
	nonAskTask := &TaskFollowup{Path: nonAskTaskPath, CreatedAt: base, Decision: plain.ID, Version: 1}
	sp.st.TaskFollowups = map[string]*TaskFollowup{
		coldTaskPath:   coldTask,
		nonAskTaskPath: nonAskTask,
	}
	sp.mu.Unlock()
	if _, err := sp.db.Exec(`INSERT INTO task_followups(path,data) VALUES(?,?),(?,?)`,
		coldTaskPath, `{"path":"tasks/cold-card.md","waiting":true,"decision":"`+card.ID+`","version":1}`,
		nonAskTaskPath, `{"path":"tasks/cold-non-ask.md","decision":"`+plain.ID+`","version":1}`); err != nil {
		t.Fatal(err)
	}

	// Unrelated dry run must complete promptly without waiting on a second DB connection.
	waitBefore := sp.db.Stats().WaitCount
	dryCtx, dryCancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer dryCancel()
	if preview, err := sp.organizeTopics(dryCtx, topicOrganizeRequest{From: "Other", To: "OtherNew", DryRun: true}); err != nil {
		t.Fatalf("unrelated dry run failed: %v", err)
	} else if preview.Entries != 1 || preview.Tasks != 0 {
		t.Fatalf("unrelated dry run = %+v, want entries=1 tasks=0", preview)
	}
	if err := dryCtx.Err(); err != nil {
		t.Fatalf("unrelated dry run hit deadline (single-conn deadlock): %v", err)
	}
	if got := sp.db.Stats().WaitCount - waitBefore; got != 0 {
		t.Fatalf("unrelated dry run waited %d times for a DB connection", got)
	}

	// Real rename of OldCard (with cache cleared again) must also complete without waiting.
	sp.mu.Lock()
	sp.heldCache = nil
	sp.mu.Unlock()
	waitBefore = sp.db.Stats().WaitCount
	mvCtx, mvCancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer mvCancel()
	res, err := sp.organizeTopics(mvCtx, topicOrganizeRequest{From: "OldCard", To: "NewCard"})
	if err != nil {
		t.Fatalf("rename OldCard failed: %v", err)
	}
	if err := mvCtx.Err(); err != nil {
		t.Fatalf("rename OldCard hit deadline (single-conn deadlock): %v", err)
	}
	if got := sp.db.Stats().WaitCount - waitBefore; got != 0 {
		t.Fatalf("rename OldCard waited %d times for a DB connection", got)
	}
	if res.Tasks != 1 {
		t.Fatalf("rename tasks = %d, want 1", res.Tasks)
	}
	if got := sp.st.TaskFollowups[coldTaskPath].Topic; got != "NewCard" {
		t.Fatalf("in-memory cold task topic = %q, want NewCard", got)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, coldTaskPath); got != "NewCard" {
		t.Fatalf("persisted cold task topic = %q, want NewCard", got)
	}
	if got := sp.st.TaskFollowups[nonAskTaskPath].Topic; got != "" {
		t.Fatalf("non-ask task moved to %q, want empty", got)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT COALESCE(data->>'topic','') FROM task_followups WHERE path=?`, nonAskTaskPath); got != "" {
		t.Fatalf("persisted non-ask task topic = %q, want empty", got)
	}
}
